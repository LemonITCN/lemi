import AppKit

/// 执行计划树（docs/desktop.md §8.11）：/sessions/{sid}/explain 的返回 {format, result} 交给核心 explain.parse，
/// 得到统一的节点列表（MySQL JSON / 传统表格、SQLite QUERY PLAN、PostgreSQL JSON，含 ANALYZE 的实际行数与耗时），
/// 画成树：全表扫描、临时表、文件排序、估算偏差等标出来；也可以切回原始内容（同网页版 ExplainTree）。
final class PlanNode {
    let j: JSON
    var children: [PlanNode] = []
    init(_ j: JSON) { self.j = j }
    var kind: String { j["kind"].str }
    var label: String { j["label"].str }
    var access: String? { j["access"].string }
    var detail: String? { j["detail"].string.flatMap { $0.isEmpty ? nil : $0 } }
    var warnings: [String] { j["warnings"].isArray ? j["warnings"].stringArray : (j["warning"].string.map { [$0] } ?? []) }
    /// 显示用的 [键, 值]：核心给的 stats，再补上实际行数与耗时（ANALYZE 时才有）
    var stats: [(String, String)] {
        var out = j["stats"].arrayValue.map { ($0[0].str, $0[1].isNull ? "" : $0[1].str) }
        if let a = j["actual_rows"].double { out.append(("actual_rows", Format.count(Int(a)))) }
        if let t = j["time_ms"].double { out.append(("time_ms", t < 10 ? String(format: "%.2f ms", t) : String(format: "%.0f ms", t))) }
        return out
    }

    /// 核心按深度优先先序给出节点（parent 为父节点 id，根为 0），这里还原成树。
    static func tree(_ nodes: [JSON]) -> [PlanNode] {
        var byID: [Int: PlanNode] = [:]
        var roots: [PlanNode] = []
        for n in nodes {
            let p = PlanNode(n)
            byID[n["id"].intValue] = p
            if let parent = byID[n["parent"].intValue], n["parent"].intValue != 0 { parent.children.append(p) } else { roots.append(p) }
        }
        return roots
    }
}

final class ExplainView: NSView, NSOutlineViewDataSource, NSOutlineViewDelegate {
    private let outline = NSOutlineView()
    private let raw = CodeEditor(lineNumbers: false, editable: false)
    private let modeSeg = SegmentBar(items: [tr("explain.tree"), tr("explain.raw")])
    private var roots: [PlanNode] = []
    private let scroll = NSScrollView()
    private let empty = NSTextField.secondary("")

    init(format: String, result: JSON, language: String) {
        super.init(frame: .zero)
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
        outline.indentationPerLevel = Theme.s(18)
        outline.columnAutoresizingStyle = .uniformColumnAutoresizingStyle
        scroll.documentView = outline
        scroll.hasVerticalScroller = true
        scroll.drawsBackground = false
        modeSeg.onChange = { [weak self] _ in self?.modeChanged() }
        let bar = hstack([NSTextField.label(tr("console.explain"), font: Theme.boldFont), spacer(), modeSeg], spacing: 8)
        let body = NSView()
        body.pin(scroll)
        body.pin(raw)
        body.addSubview(empty)
        empty.translatesAutoresizingMaskIntoConstraints = false
        empty.centerXAnchor.constraint(equalTo: body.centerXAnchor).isActive = true
        empty.centerYAnchor.constraint(equalTo: body.centerYAnchor).isActive = true
        raw.isHidden = true
        let v = vstack([padded(bar, NSEdgeInsets(top: 6, left: 10, bottom: 6, right: 10)), body], spacing: 0, align: .leading)
        for s in v.arrangedSubviews { s.translatesAutoresizingMaskIntoConstraints = false; s.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        pin(v)
        raw.language = format == "json" ? "json" : language
        Task { @MainActor [weak self] in
            do {
                let r = try await Core.shared.call("explain.parse", ["language": JSON(language), "format": JSON(format), "plan": result])
                self?.show(nodes: r["nodes"].arrayValue, raw: r["raw"].str)
            } catch {
                // 核心不认识这份计划：只给原始内容
                self?.show(nodes: [], raw: result["rows"].arrayValue.map { $0.arrayValue.map { $0.isNull ? "NULL" : $0.str }.joined(separator: "  ") }.joined(separator: "\n"))
            }
        }
    }
    required init?(coder: NSCoder) { fatalError() }

    private func show(nodes: [JSON], raw text: String) {
        roots = PlanNode.tree(nodes)
        raw.string = text
        outline.reloadData()
        outline.expandItem(nil, expandChildren: true)
        if roots.isEmpty { modeSeg.selected = 1 }
        modeChanged()
    }

    private func modeChanged() {
        let tree = modeSeg.selected == 0
        scroll.isHidden = !tree || roots.isEmpty
        raw.isHidden = tree
        empty.isHidden = !(tree && roots.isEmpty)
        empty.stringValue = tr("common.empty")
    }

    func outlineView(_ o: NSOutlineView, numberOfChildrenOfItem item: Any?) -> Int { ((item as? PlanNode)?.children ?? roots).count }
    func outlineView(_ o: NSOutlineView, child index: Int, ofItem item: Any?) -> Any { ((item as? PlanNode)?.children ?? roots)[index] }
    func outlineView(_ o: NSOutlineView, isItemExpandable item: Any) -> Bool { !((item as? PlanNode)?.children.isEmpty ?? true) }

    private static func statName(_ k: String) -> String {
        if L10n.has("explain.stat." + k) { return tr("explain.stat." + k) }
        if L10n.has("client.explain." + k) { return tr("client.explain." + k) }
        return k
    }

    func outlineView(_ o: NSOutlineView, viewFor tableColumn: NSTableColumn?, item: Any) -> NSView? {
        guard let n = item as? PlanNode else { return nil }
        var parts: [NSView] = []
        let iconName = n.kind == "table" ? "table" : (n.kind == "query_block" ? "code" : (n.kind == "step" ? "chevron-right" : "explain"))
        let icon = NSImageView(image: Icons.image(iconName, size: Theme.s(14)))
        icon.contentTintColor = .tertiaryLabelColor
        icon.translatesAutoresizingMaskIntoConstraints = false
        icon.widthAnchor.constraint(equalToConstant: Theme.s(14)).isActive = true
        icon.heightAnchor.constraint(equalToConstant: Theme.s(14)).isActive = true
        parts.append(icon)
        let mono = n.kind == "table" || n.kind == "step"
        let title = NSTextField.label(n.label, font: mono ? Theme.mono(12) : Theme.boldFont)
        if mono { title.font = NSFont.monospacedSystemFont(ofSize: Theme.s(12), weight: .semibold) }
        parts.append(title)
        if let a = n.access { parts.append(Badge(a, color: a == "ALL" ? Palette.color("danger") : (a == "index" ? Palette.color("warning") : .secondaryLabelColor))) }
        for w in n.warnings { parts.append(Badge(L10n.has("explain.warn." + w) ? tr("explain.warn." + w) : w, color: Palette.color("danger"))) }
        for (k, v) in n.stats {
            let s = v.isEmpty ? Self.statName(k) : Self.statName(k) + " " + v
            parts.append(NSTextField.label(s, font: Theme.smallFont, color: .secondaryLabelColor))
        }
        // 多出来的宽度给末尾的空白，内容靠左
        let row = hstack(parts + [spacer()], spacing: 7)
        let cell = NSTableCellView()
        if let c = n.detail {
            let cond = NSTextField.label(c, font: Theme.mono(11), color: .tertiaryLabelColor)
            cond.maximumNumberOfLines = 0
            cond.lineBreakMode = .byCharWrapping
            let v = vstack([row, cond], spacing: 2, align: .leading)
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
