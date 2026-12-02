import AppKit

/// 执行计划树：/sessions/{sid}/explain 的返回 {format: json|table, result}。
/// MySQL 的 JSON 计划与 SQLite 的 QUERY PLAN 都画成树，全表扫描、临时表、文件排序标出来；也可以切回原始内容（同网页版 ExplainTree）。
final class PlanNode {
    var kind: String
    var label: String
    var access: String?
    var stats: [(String, String)] = []
    var condition: String?
    var warn: [String] = []
    var children: [PlanNode] = []
    init(kind: String, label: String) { self.kind = kind; self.label = label }
}

enum ExplainParser {
    static let ops = ["ordering_operation": "ORDER BY", "grouping_operation": "GROUP BY", "duplicates_removal": "DISTINCT", "windowing": "WINDOW",
                      "nested_loop": "NESTED LOOP", "union_result": "UNION", "buffer_result": "BUFFER"]

    static func tableNode(_ t: JSON) -> PlanNode {
        let n = PlanNode(kind: "table", label: t["table_name"].string ?? "?")
        n.access = t["access_type"].string
        if let k = t["key"].string { n.stats.append(("key", k + (t["used_key_parts"].isArray ? "(\(t["used_key_parts"].stringArray.joined(separator: ", ")))" : ""))) } else if !t["possible_keys"].arrayValue.isEmpty {
            n.stats.append(("possible_keys", t["possible_keys"].stringArray.joined(separator: ", ")))
        }
        if !t["ref"].arrayValue.isEmpty { n.stats.append(("ref", t["ref"].stringArray.joined(separator: ", "))) }
        if !t["rows_examined_per_scan"].isNull { n.stats.append(("rows", t["rows_examined_per_scan"].str)) }
        if !t["filtered"].isNull { n.stats.append(("filtered", t["filtered"].str + "%")) }
        if let c = t["cost_info"]["prefix_cost"].string ?? (t["cost_info"]["prefix_cost"].isNull ? nil : t["cost_info"]["prefix_cost"].str) { n.stats.append(("cost", c)) }
        if t["using_index"].boolValue { n.stats.append(("using_index", "")) }
        n.condition = t["attached_condition"].string
        if n.access == "ALL" { n.warn.append("full_scan") }
        if n.access == "index" && t["attached_condition"].isNull && !t["using_index"].boolValue { n.warn.append("full_index") }
        if t["materialized_from_subquery"]["query_block"].isObject { n.children.append(queryBlock(t["materialized_from_subquery"]["query_block"])) }
        for k in ["attached_subqueries", "optimized_away_subqueries"] {
            for q in t[k].arrayValue where q["query_block"].isObject { n.children.append(queryBlock(q["query_block"])) }
        }
        return n
    }

    static func expand(_ o: JSON, into: inout [PlanNode]) {
        guard o.isObject else { return }
        if o["table"].isObject { into.append(tableNode(o["table"])) }
        if let nl = o["nested_loop"].array {
            let n = PlanNode(kind: "nested_loop", label: ops["nested_loop"]!)
            for x in nl { expand(x, into: &n.children) }
            into.append(n)
        }
        for k in ["ordering_operation", "grouping_operation", "duplicates_removal", "windowing", "buffer_result"] {
            let v = o[k]
            guard v.isObject else { continue }
            let n = PlanNode(kind: k, label: ops[k]!)
            if v["using_temporary_table"].boolValue { n.warn.append("temporary") }
            if v["using_filesort"].boolValue { n.warn.append("filesort") }
            expand(v, into: &n.children)
            into.append(n)
        }
        if o["union_result"].isObject {
            let u = o["union_result"]
            let n = PlanNode(kind: "union_result", label: ops["union_result"]! + (u["table_name"].string.map { " " + $0 } ?? ""))
            if u["using_temporary_table"].boolValue { n.warn = ["temporary"] }
            for q in u["query_specifications"].arrayValue where q["query_block"].isObject { n.children.append(queryBlock(q["query_block"])) }
            into.append(n)
        }
        for k in ["optimized_away_subqueries", "select_list_subqueries", "having_subqueries"] {
            for q in o[k].arrayValue where q["query_block"].isObject { into.append(queryBlock(q["query_block"])) }
        }
    }

    static func queryBlock(_ qb: JSON) -> PlanNode {
        let n = PlanNode(kind: "query_block", label: qb["select_id"].isNull ? "QUERY" : "SELECT #" + qb["select_id"].str)
        if !qb["cost_info"]["query_cost"].isNull { n.stats.append(("cost", qb["cost_info"]["query_cost"].str)) }
        if let m = qb["message"].string { n.stats.append(("message", m)) }
        expand(qb, into: &n.children)
        return n
    }

    static func mysql(_ text: String) -> PlanNode? {
        guard let j = try? JSON.parse(text), j["query_block"].isObject else { return nil }
        return queryBlock(j["query_block"])
    }

    static func sqlite(_ rows: [[JSON]]) -> [PlanNode] {
        var byId: [String: PlanNode] = [:]
        var roots: [PlanNode] = []
        for r in rows {
            let id = r.count > 0 ? r[0].str : "", parent = r.count > 1 ? r[1].str : "", detail = r.count > 3 ? r[3].str : ""
            let n = PlanNode(kind: "step", label: detail)
            let up = detail.uppercased()
            if up.hasPrefix("SCAN") && !(up.contains("USING") && up.contains("INDEX")) { n.warn = ["full_scan"] }
            if up.contains("USE TEMP B-TREE") { n.warn.append("temporary") }
            byId[id] = n
            if let p = byId[parent], parent != "0" { p.children.append(n) } else { roots.append(n) }
        }
        return roots
    }
}

final class ExplainView: NSView, NSOutlineViewDataSource, NSOutlineViewDelegate {
    private let outline = NSOutlineView()
    private let raw = CodeEditor(lineNumbers: false, editable: false)
    private let modeSeg = NSSegmentedControl(labels: [tr("explain.tree"), tr("explain.raw")], trackingMode: .selectOne, target: nil, action: nil)
    private var roots: [PlanNode] = []
    private let scroll = NSScrollView()

    init(format: String, result: JSON, language: String) {
        super.init(frame: .zero)
        let rows = result["rows"].arrayValue.map { $0.arrayValue }
        if format == "json" {
            let s = rows.first?.first?.str ?? ""
            if let p = ExplainParser.mysql(s) { roots = [p] }
            raw.string = (try? JSON.parse(s).pretty()) ?? s
            raw.language = "es"
        } else {
            roots = ExplainParser.sqlite(rows)
            raw.string = rows.map { $0.map { $0.isNull ? "NULL" : $0.str }.joined(separator: "  ") }.joined(separator: "\n")
            raw.language = language
        }
        let col = NSTableColumn(identifier: .init("n"))
        col.resizingMask = .autoresizingMask
        outline.addTableColumn(col)
        outline.outlineTableColumn = col
        outline.headerView = nil
        outline.rowHeight = Theme.s(22)
        outline.usesAutomaticRowHeights = true
        outline.dataSource = self
        outline.delegate = self
        outline.style = .plain
        outline.columnAutoresizingStyle = .uniformColumnAutoresizingStyle
        scroll.documentView = outline
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        modeSeg.selectedSegment = 0
        modeSeg.controlSize = .small
        modeSeg.target = self
        modeSeg.action = #selector(modeChanged)
        let bar = hstack([NSTextField.label(tr("console.explain"), font: Theme.boldFont), spacer(), modeSeg], spacing: 8)
        let body = NSView()
        body.pin(scroll)
        body.pin(raw)
        raw.isHidden = true
        let v = vstack([padded(bar, NSEdgeInsets(top: 6, left: 10, bottom: 6, right: 10)), body], spacing: 0, align: .leading)
        for s in v.arrangedSubviews { s.translatesAutoresizingMaskIntoConstraints = false; s.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        pin(v)
        outline.reloadData()
        outline.expandItem(nil, expandChildren: true)
    }
    required init?(coder: NSCoder) { fatalError() }

    @objc private func modeChanged() {
        let tree = modeSeg.selectedSegment == 0
        scroll.isHidden = !tree
        raw.isHidden = tree
    }

    func outlineView(_ o: NSOutlineView, numberOfChildrenOfItem item: Any?) -> Int { ((item as? PlanNode)?.children ?? roots).count }
    func outlineView(_ o: NSOutlineView, child index: Int, ofItem item: Any?) -> Any { ((item as? PlanNode)?.children ?? roots)[index] }
    func outlineView(_ o: NSOutlineView, isItemExpandable item: Any) -> Bool { !((item as? PlanNode)?.children.isEmpty ?? true) }

    func outlineView(_ o: NSOutlineView, viewFor tableColumn: NSTableColumn?, item: Any) -> NSView? {
        guard let n = item as? PlanNode else { return nil }
        var parts: [NSView] = []
        let title = NSTextField.label(n.label, font: n.kind == "table" ? Theme.boldFont : Theme.font)
        parts.append(title)
        if let a = n.access { parts.append(Badge(a, color: a == "ALL" ? Palette.color("danger") : .secondaryLabelColor)) }
        for w in n.warn { parts.append(Badge(tr("explain.warn." + w), color: Palette.color("warning"))) }
        for (k, v) in n.stats {
            let s = v.isEmpty ? tr("explain.stat." + k) : tr("explain.stat." + k) + " " + v
            parts.append(NSTextField.label(s, font: Theme.smallFont, color: .secondaryLabelColor))
        }
        let row = hstack(parts, spacing: 8)
        let cell = NSTableCellView()
        if let c = n.condition {
            let cond = NSTextField.label(c, font: Theme.mono(11), color: .tertiaryLabelColor)
            let v = vstack([row, cond], spacing: 2)
            cell.pin(v, insets: NSEdgeInsets(top: 3, left: 2, bottom: 3, right: 4))
        } else {
            cell.pin(row, insets: NSEdgeInsets(top: 3, left: 2, bottom: 3, right: 4))
        }
        return cell
    }
}

/// 二维码位图（核心给的 {size, bits}，docs/desktop.md §4.4 QR）：三端照位图画，不需要二维码库。
final class QRView: NSView {
    private var size = 0
    private var bits: [UInt8] = []
    override var isFlipped: Bool { true }

    func set(_ qr: JSON) {
        size = qr["size"].intValue
        bits = [UInt8](Data(base64Encoded: qr["bits"].str) ?? Data())
        needsDisplay = true
    }

    override func draw(_ dirtyRect: NSRect) {
        NSColor.white.setFill()
        bounds.fill()
        guard size > 0 else { return }
        let quiet: CGFloat = 4
        let cell = floor(min(bounds.width, bounds.height) / (CGFloat(size) + quiet * 2))
        let total = cell * CGFloat(size)
        let ox = floor((bounds.width - total) / 2), oy = floor((bounds.height - total) / 2)
        NSColor.black.setFill()
        for y in 0..<size {
            for x in 0..<size {
                let i = y * size + x
                guard i / 8 < bits.count else { continue }
                if bits[i / 8] & (0x80 >> UInt8(i % 8)) != 0 {
                    NSRect(x: ox + CGFloat(x) * cell, y: oy + CGFloat(y) * cell, width: cell, height: cell).fill()
                }
            }
        }
    }
}
