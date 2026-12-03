import AppKit
import CoreText

/// 数据表格（spec §9.1，对标 DataGrip）：自绘、行列双向虚拟化，10 万行流畅。
/// 结构：NSScrollView 只负责滚动条与滚动手势（文档视图是一个空的尺寸占位），
/// 盖在内容区上的 GridCanvas 一次画出表头、行号、冻结列与单元格，按滚动位置只画可见部分。
/// 显示坐标（行、列）经 dataIndex 映射到数据坐标，转置、隐藏列、冻结列都只改映射。
public final class DataGridView: NSView {
    public let model = GridModel()

    // MARK: 配置
    public var editable = false { didSet { canvas.needsDisplay = true } }
    /// 驱动查询语言（sql:mysql …），复制为 INSERT / UPDATE / WHERE 时决定方言
    public var language = "sql:mysql"
    /// 数据模型：relational | document | search | keyvalue（docs/drivers.md §5）。非关系库为文档类结果：
    /// 字段可以缺失（空格子为 $none、可「删除字段」，没有 DEFAULT），已有行的键不能改，复制没有 SQL 格式，按此值筛选生成过滤器 / query string
    public var dataModel = "relational"
    public var docMode: Bool { dataModel != "relational" }
    public var tableName: String?
    public var dbName: String?
    public var keyCols: [String] = []
    public var readonlyCols = Set<String>()
    public var nullable: [String: Bool] = [:]
    public var enums: [String: [String]] = [:]
    public var rowOffset = 0 { didSet { recompute() } }
    public var sort: (col: String, dir: String)? { didSet { canvas.needsDisplay = true } }
    public var nullText: String { ClientSettings.shared.nullText }

    // MARK: 回调
    /// 点表头排序：(列名, "asc" / "desc" / nil)
    public var onSort: ((String, String?) -> Void)?
    /// 按此值筛选：关系库为 WHERE 片段，文档库为过滤器 JSON，搜索库为 query string（键值库没有）
    public var onFilter: ((String) -> Void)?
    public var onSubmit: (() -> Void)?
    public var onChanged: ((Int) -> Void)?
    public var onSelection: (() -> Void)?
    /// 取完整值（被截断的长文本 / 二进制），参数为数据坐标
    public var loadFull: ((Int, Int) async throws -> JSON)?
    /// 单元格右键菜单的附加项（外键跳转等），参数为数据坐标
    public var extraCellMenu: ((Int, Int) -> [NSMenuItem])?

    // MARK: 视图
    let scroll = NSScrollView()
    private let clip = GridClipView()
    private let sizer = FlippedView()
    let canvas = GridCanvas()

    // MARK: 布局状态
    private var widths: [CGFloat] = []
    private var widthsT: [Int: CGFloat] = [:]
    public private(set) var hiddenCols = Set<Int>()
    public private(set) var frozen = 0
    public private(set) var transposed = false
    private var visCols: [Int] = []
    private var lefts: [CGFloat] = [0]
    private(set) var rowH: CGFloat = 22
    private(set) var headH: CGFloat = 26
    private(set) var gutterW: CGFloat = 44

    // MARK: 选择（显示坐标）
    struct Range { var r0, r1, c0, c1: Int
        func contains(_ r: Int, _ c: Int) -> Bool { r >= r0 && r <= r1 && c >= c0 && c <= c1 }
    }
    private var ranges: [Range] = [Range(r0: 0, r1: 0, c0: 0, c1: 0)]
    private var anchor = (r: 0, c: 0)
    private var focusCell = (r: 0, c: 0)

    // MARK: 编辑
    private var editor: NSTextField?
    private var editing: (r: Int, c: Int)?
    private var specialCache: [Int: String] = [:]
    private var specialPending: [Int: (JSON, String)] = [:]
    private let specialFlush = Debouncer(ms: 20)
    private var lineCache: [String: (CTLine, CGFloat)] = [:]

    public override init(frame: NSRect) {
        super.init(frame: frame)
        clip.drawsBackground = false
        scroll.contentView = clip
        scroll.documentView = sizer
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        scroll.autohidesScrollers = true
        scroll.drawsBackground = false
        scroll.borderType = .noBorder
        scroll.scrollerStyle = .overlay
        pin(scroll)
        canvas.grid = self
        scroll.addSubview(canvas, positioned: .above, relativeTo: clip)
        clip.onScroll = { [weak self] in self?.didScroll() }
        clip.onFrame = { [weak self] in self?.layoutCanvas() }
        Theme.changed.on(self) { [weak self] in self?.themeChanged() }
        ClientSettings.shared.changed.on(self) { [weak self] in self?.themeChanged() }
        setAccessibilityRole(.table)
        recompute()
    }

    public required init?(coder: NSCoder) { fatalError() }

    public override func layout() {
        super.layout()
        layoutCanvas()
    }

    private func layoutCanvas() {
        canvas.frame = clip.frame
        canvas.needsDisplay = true
        positionEditor()
    }

    private func themeChanged() {
        lineCache.removeAll()
        initWidths()
        recompute()
    }

    private func didScroll() {
        canvas.needsDisplay = true
        positionEditor()
    }

    public override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        canvas.needsDisplay = true
    }

    // MARK: 数据

    /// 没获得焦点时不画选区与焦点框（只读的嵌入表格用）
    public var hidesSelectionWhenInactive = false

    public func setData(columns: [ResultColumn], rows: [[JSON]]) {
        cancelEdit()
        model.setData(columns: columns, rows: rows)
        specialCache.removeAll()
        hiddenCols = hiddenCols.filter { $0 < columns.count }
        frozen = min(frozen, columns.count)
        initWidths()
        ranges = [Range(r0: 0, r1: 0, c0: 0, c1: 0)]
        anchor = (0, 0); focusCell = (0, 0)
        recompute()
        clip.scroll(to: .zero)
        scroll.reflectScrolledClipView(clip)
        emitChanged()
    }

    public func appendRows(_ rows: [[JSON]]) {
        model.appendRows(rows)
        recompute()
    }

    public var changeCount: Int { model.changeCount }
    public func editsPayload() -> JSON { model.editsPayload() }

    public func revertAll() {
        cancelEdit()
        model.revertAll()
        specialCache.removeAll()
        recompute()
        emitChanged()
    }

    private func emitChanged() { onChanged?(model.changeCount) }

    // MARK: 映射

    private var displayRows: Int { transposed ? visCols.count : model.total }
    private var displayCols: Int { transposed ? model.total : visCols.count }

    /// 显示坐标 → 数据坐标 (行, 列)
    private func dataIndex(_ dr: Int, _ dc: Int) -> (Int, Int) {
        transposed ? (dc, visCols[dr]) : (dr, visCols[dc])
    }

    private func displayIndex(dataRow r: Int, dataCol c: Int) -> (Int, Int)? {
        guard let vc = visCols.firstIndex(of: c) else { return nil }
        return transposed ? (vc, r) : (r, vc)
    }

    private func colEditable(_ c: Int) -> Bool {
        guard editable, c < model.columns.count else { return false }
        let col = model.columns[c]
        if !docMode && !col.fromTable { return false }
        return !readonlyCols.contains(col.fieldName)
    }

    /// 单元格能否编辑：文档的键（_id）不能改，只有新行可以指定
    private func cellEditable(_ r: Int, _ c: Int) -> Bool {
        guard colEditable(c) else { return false }
        if docMode && r < model.n0 && keyCols.contains(model.columns[c].fieldName) { return false }
        return true
    }

    // MARK: 尺寸

    private func initWidths() {
        let font = Theme.gridFont, hfont = Theme.gridHeaderFont
        let sample = model.rows.prefix(60)
        widths = model.columns.enumerated().map { (c, col) in
            var w = (col.name as NSString).size(withAttributes: [.font: hfont]).width + Theme.s(46)
            for row in sample where c < row.count {
                let t = CellText.display(row[c], nullText: nullText).0
                let s = t.count > 60 ? String(t.prefix(60)) : t
                w = max(w, (s as NSString).size(withAttributes: [.font: font]).width + Theme.s(16))
            }
            return min(Theme.s(380), max(Theme.s(64), ceil(w)))
        }
    }

    private func recompute() {
        rowH = Theme.gridRowHeight
        headH = (rowH + Theme.s(4)).rounded()
        visCols = (0..<model.columns.count).filter { !hiddenCols.contains($0) }
        var L: [CGFloat] = [0]
        var x: CGFloat = 0
        for dc in 0..<displayCols {
            x += transposed ? (widthsT[dc] ?? Theme.s(220)) : widths[visCols[dc]]
            L.append(x)
        }
        lefts = L
        let font = Theme.gridFont
        if transposed {
            var w: CGFloat = Theme.s(60)
            for c in visCols { w = max(w, (model.columns[c].name as NSString).size(withAttributes: [.font: Theme.gridHeaderFont]).width + Theme.s(26)) }
            gutterW = min(Theme.s(260), ceil(w))
        } else {
            let digits = String(max(1, model.total + rowOffset)).count
            gutterW = ceil(CGFloat(digits) * (("0" as NSString).size(withAttributes: [.font: font]).width) + Theme.s(24))
        }
        let totalW = lefts.last ?? 0
        sizer.frame = NSRect(x: 0, y: 0, width: gutterW + totalW, height: headH + CGFloat(displayRows) * rowH)
        clampSelection()
        canvas.needsDisplay = true
        positionEditor()
    }

    private var frozenCount: Int { transposed ? 0 : min(frozen, displayCols) }
    private var frozenW: CGFloat { lefts[frozenCount] }
    private var offset: NSPoint { clip.bounds.origin }

    /// 显示列在画布上的 x（冻结列不随横向滚动）
    private func colX(_ dc: Int) -> CGFloat {
        dc < frozenCount ? gutterW + lefts[dc] : gutterW + lefts[dc] - offset.x
    }
    private func rowY(_ dr: Int) -> CGFloat { headH + CGFloat(dr) * rowH - offset.y }
    private func colWidth(_ dc: Int) -> CGFloat { lefts[dc + 1] - lefts[dc] }

    func cellRect(_ dr: Int, _ dc: Int) -> NSRect {
        NSRect(x: colX(dc), y: rowY(dr), width: colWidth(dc), height: rowH)
    }

    private func displayRow(atY y: CGFloat) -> Int? {
        guard y >= headH else { return nil }
        let r = Int(floor((y - headH + offset.y) / rowH))
        return r >= 0 && r < displayRows ? r : nil
    }

    private func displayCol(atX x: CGFloat) -> Int? {
        guard x >= gutterW else { return nil }
        let fx = x - gutterW
        if fx < frozenW {
            for dc in 0..<frozenCount where fx >= lefts[dc] && fx < lefts[dc + 1] { return dc }
        }
        let cx = fx + offset.x
        var lo = frozenCount, hi = displayCols - 1
        while lo <= hi {
            let mid = (lo + hi) / 2
            if cx < lefts[mid] { hi = mid - 1 } else if cx >= lefts[mid + 1] { lo = mid + 1 } else { return mid }
        }
        return nil
    }

    private func visibleRowRange() -> Swift.Range<Int> {
        let h = canvas.bounds.height
        let a = max(0, Int(floor(offset.y / rowH)))
        let b = min(displayRows, Int(ceil((offset.y + h - headH) / rowH)) + 1)
        return a..<max(a, b)
    }

    private func visibleColRange() -> Swift.Range<Int> {
        let w = canvas.bounds.width - gutterW - frozenW
        let x0 = offset.x + frozenW, x1 = x0 + w
        var a = frozenCount
        while a < displayCols && lefts[a + 1] <= x0 { a += 1 }
        var b = a
        while b < displayCols && lefts[b] < x1 { b += 1 }
        return a..<b
    }

    // MARK: 绘制

    private struct Styles {
        let font: NSFont, italic: NSFont, header: NSFont, small: NSFont
    }

    private func line(_ text: String, _ font: NSFont, key: String) -> (CTLine, CGFloat) {
        let k = key + "\u{1}" + text
        if let l = lineCache[k] { return l }
        if lineCache.count > 6000 { lineCache.removeAll(keepingCapacity: true) }
        let attr = NSAttributedString(string: text, attributes: [.font: font, NSAttributedString.Key(kCTForegroundColorFromContextAttributeName as String): true])
        let l = CTLineCreateWithAttributedString(attr)
        let w = CGFloat(CTLineGetTypographicBounds(l, nil, nil, nil))
        lineCache[k] = (l, w)
        return (l, w)
    }

    /// 在矩形里画一行文字（左/右对齐，超长省略号，可加删除线）。
    private func drawText(_ ctx: CGContext, _ text: String, font: NSFont, fontKey: String, color: NSColor, in r: NSRect, right: Bool = false, strike: Bool = false) {
        guard !text.isEmpty, r.width > 6 else { return }
        var (l, w) = line(text, font, key: fontKey)
        let pad = Theme.s(6)
        let avail = r.width - pad * 2
        if w > avail {
            let ell = CTLineCreateWithAttributedString(NSAttributedString(string: "…", attributes: [.font: font, NSAttributedString.Key(kCTForegroundColorFromContextAttributeName as String): true]))
            if let t = CTLineCreateTruncatedLine(l, Double(avail), .end, ell) { l = t; w = min(w, avail) }
        }
        let x = right ? r.maxX - pad - w : r.minX + pad
        let baseline = r.midY + (font.ascender + font.descender) / 2
        ctx.saveGState()
        ctx.clip(to: r)
        ctx.setFillColor(color.cgColor)
        ctx.textMatrix = CGAffineTransform(scaleX: 1, y: -1)
        ctx.textPosition = CGPoint(x: x, y: baseline)
        CTLineDraw(l, ctx)
        if strike {
            ctx.setStrokeColor(color.cgColor)
            ctx.setLineWidth(1)
            ctx.move(to: CGPoint(x: x, y: r.midY + 0.5))
            ctx.addLine(to: CGPoint(x: x + w, y: r.midY + 0.5))
            ctx.strokePath()
        }
        ctx.restoreGState()
    }

    func draw(_ dirty: NSRect, in ctx: CGContext) {
        let B = canvas.bounds
        let bg = NSColor.controlBackgroundColor
        bg.setFill()
        ctx.fill(dirty)
        let font = Theme.gridFont
        let italic = NSFontManager.shared.convert(font, toHaveTrait: .italicFontMask)
        let headerFont = Theme.gridHeaderFont
        let small = NSFont.systemFont(ofSize: max(9, font.pointSize - 2))
        let gridLine = NSColor.separatorColor.withAlphaComponent(0.55)
        let selColor = Palette.color("selection")
        // 只读的嵌入表格（报告、对话里的结果表）没获得焦点时不画选区与焦点框
        let showSel = !hidesSelectionWhenInactive || canvas.window?.firstResponder === canvas
        let accent = Palette.color("accent")
        let rows = visibleRowRange()
        let cols = visibleColRange()

        // 单元格：先画可滚动部分，再画冻结列（盖在上面）
        func drawCells(_ dcs: [Int], clipRect: NSRect) {
            ctx.saveGState()
            ctx.clip(to: clipRect)
            for dr in rows {
                let y = rowY(dr)
                let odd = dr % 2 == 1
                for dc in dcs {
                    let (r, c) = dataIndex(dr, dc)
                    let rect = NSRect(x: colX(dc), y: y, width: colWidth(dc), height: rowH)
                    if !rect.intersects(dirty) { continue }
                    let state = model.rowState(r)
                    var fill: NSColor? = odd ? NSColor.labelColor.withAlphaComponent(0.022) : nil
                    switch state {
                    case .inserted: fill = Palette.color("grid_inserted")
                    case .deleted: fill = Palette.color("grid_deleted")
                    default: if model.isEdited(r, c) { fill = Palette.color("grid_modified") }
                    }
                    if let f = fill { f.setFill(); ctx.fill(rect) }
                    if showSel, ranges.contains(where: { $0.contains(dr, dc) }) { selColor.setFill(); ctx.fill(rect) }
                    let v = model.value(r, c)
                    let col = model.columns[c]
                    var (text, style) = CellText.display(v, nullText: nullText)
                    if style == .special || style == .json, let t = cachedSpecial(r, c, v, kind: col.kind) { text = t }
                    let isRightAligned = col.isNumeric && style == .normal
                    switch style {
                    case .null:
                        drawText(ctx, text, font: italic, fontKey: "i", color: Palette.color("grid_null"), in: rect, right: isRightAligned, strike: state == .deleted)
                    case .special, .json:
                        drawText(ctx, text, font: font, fontKey: "n", color: .secondaryLabelColor, in: rect, strike: state == .deleted)
                    case .none:
                        drawText(ctx, "—", font: font, fontKey: "n", color: .quaternaryLabelColor, in: rect)
                    case .normal:
                        drawText(ctx, text, font: font, fontKey: "n", color: state == .deleted ? .secondaryLabelColor : .labelColor, in: rect, right: isRightAligned, strike: state == .deleted)
                    }
                    gridLine.setFill()
                    ctx.fill(NSRect(x: rect.maxX - 1, y: rect.minY, width: 1, height: rect.height))
                    ctx.fill(NSRect(x: rect.minX, y: rect.maxY - 1, width: rect.width, height: 1))
                }
            }
            // 焦点单元格
            if showSel, focusCell.r < displayRows, focusCell.c < displayCols, dcs.contains(focusCell.c), rows.contains(focusCell.r), editing == nil {
                let fr = cellRect(focusCell.r, focusCell.c).insetBy(dx: 0.75, dy: 0.75)
                ctx.setStrokeColor(accent.cgColor)
                ctx.setLineWidth(1.5)
                ctx.stroke(fr.insetBy(dx: 0.25, dy: 0.25))
            }
            ctx.restoreGState()
        }
        let scrollClip = NSRect(x: gutterW + frozenW, y: headH, width: max(0, B.width - gutterW - frozenW), height: max(0, B.height - headH))
        drawCells(Array(cols), clipRect: scrollClip)
        if frozenCount > 0 {
            let fclip = NSRect(x: gutterW, y: headH, width: frozenW, height: max(0, B.height - headH))
            bg.setFill(); ctx.fill(fclip)
            drawCells(Array(0..<frozenCount), clipRect: fclip)
            NSColor.separatorColor.setFill()
            ctx.fill(NSRect(x: gutterW + frozenW - 1, y: 0, width: 1.5, height: B.height))
        }

        // 表头
        let headBG = NSColor.windowBackgroundColor
        func drawHeader(_ dcs: [Int], clipRect: NSRect) {
            ctx.saveGState()
            ctx.clip(to: clipRect)
            headBG.setFill(); ctx.fill(clipRect)
            for dc in dcs {
                let rect = NSRect(x: colX(dc), y: 0, width: colWidth(dc), height: headH)
                let fullCol = ranges.contains { $0.c0 <= dc && dc <= $0.c1 && $0.r0 == 0 && $0.r1 == displayRows - 1 && displayRows > 0 }
                if fullCol { selColor.setFill(); ctx.fill(rect) }
                if transposed {
                    let r = dc
                    let st = model.rowState(r)
                    let label = r < model.n0 ? "#\(r + 1 + rowOffset)" : "+"
                    let color: NSColor = st == .inserted ? Palette.color("success") : (st == .deleted ? Palette.color("danger") : .secondaryLabelColor)
                    drawText(ctx, label, font: headerFont, fontKey: "h", color: color, in: rect)
                } else {
                    let c = visCols[dc]
                    let col = model.columns[c]
                    var x = rect.minX + Theme.s(6)
                    if col.pk {
                        Icons.draw("key", in: NSRect(x: x, y: rect.midY - Theme.s(5.5), width: Theme.s(11), height: Theme.s(11)), color: Palette.color("warning"), ctx: ctx)
                        x += Theme.s(14)
                    }
                    let (nl, nw) = line(col.name, headerFont, key: "h")
                    let sortW = Theme.s(16)
                    let avail = rect.maxX - sortW - x - Theme.s(4)
                    let nameRect = NSRect(x: x - Theme.s(6), y: rect.minY, width: min(nw + Theme.s(12), avail + Theme.s(12)), height: rect.height)
                    drawText(ctx, col.name, font: headerFont, fontKey: "h", color: .labelColor, in: nameRect)
                    _ = nl
                    let typeX = nameRect.maxX - Theme.s(2)
                    if avail - nw > Theme.s(30) {
                        drawText(ctx, col.type.lowercased(), font: small, fontKey: "s", color: .tertiaryLabelColor,
                                 in: NSRect(x: typeX, y: rect.minY + 1, width: rect.maxX - sortW - typeX, height: rect.height))
                    }
                    let isSorted = sort?.col == col.fieldName
                    if isSorted || onSort != nil {
                        let ir = NSRect(x: rect.maxX - sortW - Theme.s(2), y: rect.midY - Theme.s(5.5), width: Theme.s(11), height: Theme.s(11))
                        let name = isSorted && sort?.dir == "desc" ? "arrow-down" : "arrow-up"
                        Icons.draw(name, in: ir, color: isSorted ? accent : NSColor.quaternaryLabelColor, ctx: ctx)
                    }
                }
                gridLine.setFill()
                ctx.fill(NSRect(x: rect.maxX - 1, y: rect.minY + 4, width: 1, height: rect.height - 8))
            }
            NSColor.separatorColor.setFill()
            ctx.fill(NSRect(x: clipRect.minX, y: headH - 1, width: clipRect.width, height: 1))
            ctx.restoreGState()
        }
        drawHeader(Array(cols), clipRect: NSRect(x: gutterW + frozenW, y: 0, width: max(0, B.width - gutterW - frozenW), height: headH))
        if frozenCount > 0 { drawHeader(Array(0..<frozenCount), clipRect: NSRect(x: gutterW, y: 0, width: frozenW, height: headH)) }

        // 行号栏
        ctx.saveGState()
        let gclip = NSRect(x: 0, y: headH, width: gutterW, height: max(0, B.height - headH))
        ctx.clip(to: gclip)
        headBG.setFill(); ctx.fill(gclip)
        for dr in rows {
            let rect = NSRect(x: 0, y: rowY(dr), width: gutterW, height: rowH)
            let fullRow = ranges.contains { $0.r0 <= dr && dr <= $0.r1 && $0.c0 == 0 && $0.c1 == displayCols - 1 && displayCols > 0 }
            if fullRow { selColor.setFill(); ctx.fill(rect) } else if dr == focusCell.r { NSColor.labelColor.withAlphaComponent(0.05).setFill(); ctx.fill(rect) }
            if transposed {
                let c = visCols[dr]
                let col = model.columns[c]
                drawText(ctx, col.name, font: headerFont, fontKey: "h", color: .labelColor, in: rect.insetBy(dx: 2, dy: 0))
            } else {
                let st = model.rowState(dr)
                let mark: String, mc: NSColor
                switch st {
                case .inserted: mark = "+"; mc = Palette.color("success")
                case .deleted: mark = "−"; mc = Palette.color("danger")
                case .modified: mark = "•"; mc = Palette.color("warning")
                case .clean: mark = ""; mc = .clear
                }
                if !mark.isEmpty { drawText(ctx, mark, font: headerFont, fontKey: "h", color: mc, in: NSRect(x: 0, y: rect.minY, width: Theme.s(16), height: rowH)) }
                if dr < model.n0 { drawText(ctx, String(dr + 1 + rowOffset), font: small, fontKey: "s", color: .tertiaryLabelColor, in: rect, right: true) }
            }
            gridLine.setFill()
            ctx.fill(NSRect(x: 0, y: rect.maxY - 1, width: gutterW, height: 1))
        }
        NSColor.separatorColor.setFill()
        ctx.fill(NSRect(x: gutterW - 1, y: 0, width: 1, height: B.height))
        ctx.restoreGState()
        // 左上角
        headBG.setFill()
        ctx.fill(NSRect(x: 0, y: 0, width: gutterW - 1, height: headH - 1))
        NSColor.separatorColor.setFill()
        ctx.fill(NSRect(x: 0, y: headH - 1, width: gutterW, height: 1))
        if model.columns.count > 0 && model.total == 0 {
            let s = tr("grid.noRows") as NSString
            let a: [NSAttributedString.Key: Any] = [.font: Theme.font, .foregroundColor: NSColor.tertiaryLabelColor]
            let sz = s.size(withAttributes: a)
            s.draw(at: NSPoint(x: max(gutterW + 12, (B.width - sz.width) / 2), y: headH + Theme.s(24)), withAttributes: a)
        }
    }

    // MARK: 特殊单元格的核心显示文本（grid.cell_text）

    private func cachedSpecial(_ r: Int, _ c: Int, _ v: JSON, kind: String) -> String? {
        guard case .object(let o) = v, o["$bin"] != nil || o["$json"] != nil || o["$ext"] != nil else {
            if v.isArray { return lookupSpecial(r, c, v, kind) }
            return nil
        }
        return lookupSpecial(r, c, v, kind)
    }

    private func lookupSpecial(_ r: Int, _ c: Int, _ v: JSON, _ kind: String) -> String? {
        let key = r &* 4096 &+ c
        if model.isEdited(r, c) || r >= model.n0 { return nil }
        if let t = specialCache[key] { return t.isEmpty ? nil : t }
        if specialPending[key] == nil {
            specialPending[key] = (v, kind)
            specialFlush.call { [weak self] in self?.flushSpecial() }
        }
        return nil
    }

    private func flushSpecial() {
        let batch = specialPending
        specialPending.removeAll()
        if specialCache.count > 20000 { specialCache.removeAll() }
        for (key, (v, kind)) in batch {
            specialCache[key] = ""
            Task { @MainActor [weak self] in
                guard let r = try? await Core.shared.call("grid.cell_text", ["value": v, "kind": JSON(kind)]) else { return }
                let d = r["display"].string ?? r["text"].string ?? ""
                guard let self, !d.isEmpty else { return }
                self.specialCache[key] = CellText.oneLine(d)
                self.canvas.needsDisplay = true
            }
        }
    }

    // MARK: 选择

    private func clampSelection() {
        let maxR = max(0, displayRows - 1), maxC = max(0, displayCols - 1)
        focusCell = (min(focusCell.r, maxR), min(focusCell.c, maxC))
        anchor = (min(anchor.r, maxR), min(anchor.c, maxC))
        ranges = ranges.map { Range(r0: min($0.r0, maxR), r1: min($0.r1, maxR), c0: min($0.c0, maxC), c1: min($0.c1, maxC)) }
        if ranges.isEmpty { ranges = [Range(r0: focusCell.r, r1: focusCell.r, c0: focusCell.c, c1: focusCell.c)] }
    }

    private func setSelection(anchor a: (r: Int, c: Int), focus f: (r: Int, c: Int), add: Bool = false) {
        anchor = a
        focusCell = f
        let rg = Range(r0: min(a.r, f.r), r1: max(a.r, f.r), c0: min(a.c, f.c), c1: max(a.c, f.c))
        if add { ranges.append(rg) } else if ranges.isEmpty { ranges = [rg] } else if ranges.count == 1 || !add { ranges = [rg] }
        canvas.needsDisplay = true
        onSelection?()
    }

    private func extendSelection(to f: (r: Int, c: Int)) {
        focusCell = f
        let rg = Range(r0: min(anchor.r, f.r), r1: max(anchor.r, f.r), c0: min(anchor.c, f.c), c1: max(anchor.c, f.c))
        if ranges.isEmpty { ranges = [rg] } else { ranges[ranges.count - 1] = rg }
        canvas.needsDisplay = true
        onSelection?()
    }

    public func selectAll() {
        guard displayRows > 0, displayCols > 0 else { return }
        anchor = (0, 0)
        focusCell = (displayRows - 1, displayCols - 1)
        ranges = [Range(r0: 0, r1: displayRows - 1, c0: 0, c1: displayCols - 1)]
        canvas.needsDisplay = true
        onSelection?()
    }

    /// 选中的单元格（数据坐标，去重）。
    private func selectedCells() -> [(Int, Int)] {
        var seen = Set<Int>(), out: [(Int, Int)] = []
        for g in ranges {
            for dr in g.r0...g.r1 where dr < displayRows {
                for dc in g.c0...g.c1 where dc < displayCols {
                    let (r, c) = dataIndex(dr, dc)
                    if seen.insert(r &* 100_000 &+ c).inserted { out.append((r, c)) }
                }
            }
        }
        return out
    }

    /// 选中区域覆盖的数据行与数据列（按顺序）。
    private func selectedRowsCols() -> ([Int], [Int]) {
        var rs = Set<Int>(), cs = Set<Int>()
        for (r, c) in selectedCells() { rs.insert(r); cs.insert(c) }
        return (rs.sorted(), cs.sorted())
    }

    public func selectedRowList() -> [Int] { selectedRowsCols().0 }

    /// 当前选区（workspace_read_view 用）：{range:{r0,r1,c0,c1}, columns, rows}（数据坐标，值为纯文本，NULL 写 NULL）。
    public func selectionSnapshot(maxRows: Int = 100) -> JSON {
        let (rs, cs) = selectedRowsCols()
        guard let r0 = rs.first, let r1 = rs.last, let c0 = cs.first, let c1 = cs.last else {
            return ["range": .null, "columns": [], "rows": []]
        }
        let rows: [JSON] = rs.prefix(maxRows).map { r in .array(cs.map { JSON(CellText.plain(model.value(r, $0), nullText: "NULL")) }) }
        return ["range": ["r0": JSON(r0), "r1": JSON(r1), "c0": JSON(c0), "c1": JSON(c1)],
                "columns": JSON(cs.map { model.columns[$0].name }), "rows": .array(rows)]
    }

    public var focusedDataCell: (Int, Int)? {
        guard focusCell.r < displayRows, focusCell.c < displayCols else { return nil }
        return dataIndex(focusCell.r, focusCell.c)
    }

    public func scrollToRow(_ r: Int) {
        guard let (dr, dc) = displayIndex(dataRow: min(r, max(0, model.total - 1)), dataCol: visCols.first ?? 0) else { return }
        setSelection(anchor: (dr, dc), focus: (dr, dc))
        scrollIntoView(dr, dc)
    }

    func scrollIntoView(_ dr: Int, _ dc: Int) {
        var o = offset
        let viewH = canvas.bounds.height - headH
        let top = CGFloat(dr) * rowH
        if top < o.y { o.y = top } else if top + rowH > o.y + viewH { o.y = top + rowH - viewH }
        if dc >= frozenCount && dc < displayCols {
            let viewW = canvas.bounds.width - gutterW - frozenW
            let l = lefts[dc] - frozenW, r = lefts[dc + 1] - frozenW
            if l < o.x { o.x = l } else if r > o.x + viewW { o.x = r - viewW }
        }
        o.x = max(0, min(o.x, sizer.frame.width - canvas.bounds.width))
        o.y = max(0, min(o.y, sizer.frame.height - canvas.bounds.height))
        if o != offset {
            clip.scroll(to: o)
            scroll.reflectScrolledClipView(clip)
        }
    }

    // MARK: 鼠标

    private enum Drag { case none, cells, rows, cols, resize(dc: Int, x0: CGFloat, w0: CGFloat) }
    private var drag: Drag = .none

    private func resizeHit(_ p: NSPoint) -> Int? {
        guard p.y < headH else { return nil }
        for dc in Array(0..<frozenCount) + Array(visibleColRange()) {
            let x = colX(dc) + colWidth(dc)
            if abs(p.x - x) <= 4 { return dc }
        }
        return nil
    }

    func mouseDown(_ e: NSEvent, _ p: NSPoint) {
        commitEdit()
        canvas.window?.makeFirstResponder(canvas)
        let mods = e.modifierFlags
        let add = mods.contains(.command), ext = mods.contains(.shift)
        if p.y < headH && p.x < gutterW { selectAll(); return }
        if let dc = resizeHit(p) {
            drag = .resize(dc: dc, x0: p.x, w0: colWidth(dc))
            return
        }
        if p.y < headH {
            guard let dc = displayCol(atX: p.x) else { return }
            // 表头右侧的排序箭头
            if !transposed, onSort != nil, p.x > colX(dc) + colWidth(dc) - Theme.s(20) {
                let col = model.columns[visCols[dc]]
                let cur = sort?.col == col.fieldName ? sort?.dir : nil
                onSort?(col.fieldName, cur == nil ? "asc" : (cur == "asc" ? "desc" : nil))
                return
            }
            if e.clickCount == 2, !transposed, onSort != nil {
                let col = model.columns[visCols[dc]]
                let cur = sort?.col == col.fieldName ? sort?.dir : nil
                onSort?(col.fieldName, cur == nil ? "asc" : (cur == "asc" ? "desc" : nil))
                return
            }
            guard displayRows > 0 else { return }
            if ext { extendSelection(to: (displayRows - 1, dc)); ranges[ranges.count - 1].r0 = 0 } else {
                setSelection(anchor: (0, dc), focus: (displayRows - 1, dc), add: add)
            }
            drag = .cols
            return
        }
        guard let dr = displayRow(atY: p.y) else { return }
        if p.x < gutterW {
            guard displayCols > 0 else { return }
            if ext { extendSelection(to: (dr, displayCols - 1)); ranges[ranges.count - 1].c0 = 0 } else {
                setSelection(anchor: (dr, 0), focus: (dr, displayCols - 1), add: add)
            }
            drag = .rows
            return
        }
        guard let dc = displayCol(atX: p.x) else { return }
        if e.clickCount == 2 {
            let (r, c) = dataIndex(dr, dc)
            if colEditable(c) && model.rowState(r) != .deleted { startEdit(dr, dc) } else { openValuePanel(dr, dc) }
            return
        }
        if ext { extendSelection(to: (dr, dc)) } else { setSelection(anchor: (dr, dc), focus: (dr, dc), add: add) }
        drag = .cells
    }

    func mouseDragged(_ e: NSEvent, _ p: NSPoint) {
        switch drag {
        case .resize(let dc, let x0, let w0):
            let w = max(Theme.s(36), min(Theme.s(1600), w0 + p.x - x0))
            if transposed { widthsT[dc] = w } else { widths[visCols[dc]] = w }
            recompute()
        case .cells, .rows, .cols:
            autoScroll(p)
            let r = displayRow(atY: max(headH + 1, min(p.y, canvas.bounds.height - 1))) ?? (p.y < headH ? 0 : displayRows - 1)
            let c = displayCol(atX: max(gutterW + 1, min(p.x, canvas.bounds.width - 1))) ?? (p.x < gutterW ? 0 : displayCols - 1)
            switch drag {
            case .rows: extendSelection(to: (r, displayCols - 1)); ranges[ranges.count - 1].c0 = 0
            case .cols: extendSelection(to: (displayRows - 1, c)); ranges[ranges.count - 1].r0 = 0
            default: extendSelection(to: (r, c))
            }
        case .none: break
        }
    }

    func mouseUp(_ e: NSEvent, _ p: NSPoint) { drag = .none }

    private func autoScroll(_ p: NSPoint) {
        var o = offset
        let B = canvas.bounds
        if p.y > B.height { o.y += min(rowH * 3, p.y - B.height) } else if p.y < headH { o.y -= min(rowH * 3, headH - p.y) }
        if p.x > B.width { o.x += min(60, p.x - B.width) } else if p.x < gutterW + frozenW { o.x -= min(60, gutterW + frozenW - p.x) }
        o.x = max(0, min(o.x, sizer.frame.width - B.width))
        o.y = max(0, min(o.y, sizer.frame.height - B.height))
        if o != offset { clip.scroll(to: o); scroll.reflectScrolledClipView(clip) }
    }

    func cursorFor(_ p: NSPoint) -> NSCursor? { resizeHit(p) != nil ? .resizeLeftRight : nil }

    func menu(for e: NSEvent, at p: NSPoint) -> NSMenu? {
        commitEdit()
        if p.y < headH {
            guard let dc = displayCol(atX: p.x) else { return nil }
            return headerMenu(dc)
        }
        guard let dr = displayRow(atY: p.y) else { return nil }
        let dc = displayCol(atX: max(p.x, gutterW + 1)) ?? 0
        if !ranges.contains(where: { $0.contains(dr, dc) }) {
            if p.x < gutterW { setSelection(anchor: (dr, 0), focus: (dr, max(0, displayCols - 1))) } else { setSelection(anchor: (dr, dc), focus: (dr, dc)) }
        } else {
            focusCell = (dr, dc)
        }
        return cellMenu()
    }

    // MARK: 菜单

    private func headerMenu(_ dc: Int) -> NSMenu {
        let m = NSMenu(items: [])
        if !transposed {
            let c = visCols[dc]
            let col = model.columns[c]
            if onSort != nil {
                m.addItem(menuItem(tr("client.grid.sort_asc"), icon: "arrow-up") { [weak self] in self?.onSort?(col.fieldName, "asc") })
                m.addItem(menuItem(tr("client.grid.sort_desc"), icon: "arrow-down") { [weak self] in self?.onSort?(col.fieldName, "desc") })
                m.addItem(menuItem(tr("client.grid.sort_none"), enabled: sort != nil) { [weak self] in self?.onSort?(col.fieldName, nil) })
                m.addItem(.separator())
            }
            m.addItem(menuItem(tr("client.grid.copy_column_name"), icon: "copy") { Clipboard.copy(col.name) })
            m.addItem(.separator())
            m.addItem(menuItem(tr("client.grid.hide_column"), icon: "eye-off", enabled: visCols.count > 1) { [weak self] in self?.setHidden(c, true) })
            var items: [NSMenuItem] = model.columns.enumerated().map { (i, cc) in
                menuItem(cc.name, checked: !hiddenCols.contains(i)) { [weak self] in
                    guard let self else { return }
                    self.setHidden(i, !self.hiddenCols.contains(i))
                }
            }
            items.insert(menuItem(tr("client.grid.show_all_columns"), enabled: !hiddenCols.isEmpty) { [weak self] in self?.showAllColumns() }, at: 0)
            items.insert(.separator(), at: 1)
            m.addItem(submenuItem(tr("client.grid.columns"), icon: "columns", items))
            if frozenCount == dc + 1 {
                m.addItem(menuItem(tr("client.grid.unfreeze")) { [weak self] in self?.setFrozen(0) })
            } else {
                m.addItem(menuItem(tr("client.grid.freeze_to", ["name": col.name])) { [weak self] in self?.setFrozen(dc + 1) })
                if frozen > 0 { m.addItem(menuItem(tr("client.grid.unfreeze")) { [weak self] in self?.setFrozen(0) }) }
            }
            m.addItem(.separator())
        }
        m.addItem(menuItem(tr("client.grid.transpose"), icon: "transpose", checked: transposed) { [weak self] in self?.toggleTranspose() })
        return m
    }

    private func cellMenu() -> NSMenu {
        let m = NSMenu(items: [])
        let hasData = displayRows > 0 && displayCols > 0
        m.addItem(menuItem(tr("grid.copy"), icon: "copy", key: "c") { [weak self] in self?.copySelection("tsv") })
        let fmts: [(String, String)] = docMode
            ? [("csv", "CSV"), ("json", "JSON"), ("markdown", "Markdown")]
            : [("csv", "CSV"), ("json", "JSON"), ("insert", "INSERT"), ("update", "UPDATE"), ("markdown", "Markdown"), ("where", tr("grid.copyWhere"))]
        m.addItem(submenuItem(tr("grid.copyAs"), fmts.map { f in menuItem(f.1) { [weak self] in self?.copySelection(f.0) } }))
        guard hasData, let (r, c) = focusedDataCell else { return m }
        m.addItem(.separator())
        if onFilter != nil && dataModel != "keyvalue" {
            m.addItem(menuItem(tr("grid.filterBy"), icon: "filter") { [weak self] in self?.filterByFocused() })
        }
        m.addItem(menuItem(tr("grid.viewValue"), icon: "eye") { [weak self] in
            guard let self else { return }
            self.openValuePanel(self.focusCell.r, self.focusCell.c)
        })
        if editable {
            let ce = cellEditable(r, c) && model.rowState(r) != .deleted
            m.addItem(.separator())
            m.addItem(menuItem(tr("grid.edit"), icon: "edit", enabled: ce) { [weak self] in
                guard let self else { return }
                self.startEdit(self.focusCell.r, self.focusCell.c)
            })
            m.addItem(menuItem(tr("grid.paste"), icon: "paste", key: "v") { [weak self] in self?.pasteFromClipboard() })
            m.addItem(menuItem(tr("grid.setNull"), icon: "null") { [weak self] in self?.setNull() })
            if !docMode {
                m.addItem(menuItem(tr("grid.setDefault")) { [weak self] in self?.setDefault() })
            } else if dataModel != "keyvalue" {
                m.addItem(menuItem(tr("grid.deleteField"), icon: "filter-x") { [weak self] in self?.deleteField() })
            }
            m.addItem(menuItem(tr("grid.revertCell"), icon: "undo", enabled: model.isEdited(r, c)) { [weak self] in self?.revertSelected() })
            m.addItem(.separator())
            m.addItem(menuItem(tr("grid.addRow"), icon: "row-add") { [weak self] in self?.addRow() })
            m.addItem(menuItem(tr("grid.cloneRow"), icon: "duplicate") { [weak self] in self?.addRow(copyFrom: r) })
            let isDel = model.rowState(r) == .deleted
            m.addItem(menuItem(isDel ? tr("grid.undelete") : tr("grid.deleteRows"), icon: "row-remove", danger: !isDel) { [weak self] in self?.deleteSelectedRows() })
        }
        if let extra = extraCellMenu?(r, c), !extra.isEmpty {
            m.addItem(.separator())
            extra.forEach { m.addItem($0) }
        }
        m.addItem(.separator())
        m.addItem(menuItem(tr("client.grid.transpose"), icon: "transpose", checked: transposed) { [weak self] in self?.toggleTranspose() })
        return m
    }

    // MARK: 列：隐藏、冻结、转置

    public func setHidden(_ c: Int, _ h: Bool) {
        if h { if visCols.count > 1 { hiddenCols.insert(c) } } else { hiddenCols.remove(c) }
        recompute()
    }

    public func showAllColumns() { hiddenCols.removeAll(); recompute() }
    public func setFrozen(_ n: Int) { frozen = max(0, n); recompute() }

    public func toggleTranspose() {
        commitEdit()
        let f = focusedDataCell
        transposed.toggle()
        recompute()
        if let (r, c) = f, let (dr, dc) = displayIndex(dataRow: r, dataCol: c) { setSelection(anchor: (dr, dc), focus: (dr, dc)); scrollIntoView(dr, dc) }
    }

    // MARK: 键盘

    func keyDown(_ e: NSEvent) -> Bool {
        guard displayRows > 0, displayCols > 0 else { return false }
        let mods = e.modifierFlags.intersection(.deviceIndependentFlagsMask)
        let cmd = mods.contains(.command), shift = mods.contains(.shift)
        let page = max(1, Int(canvas.bounds.height / rowH) - 2)
        func move(_ dr: Int, _ dc: Int) {
            let f = (r: max(0, min(displayRows - 1, focusCell.r + dr)), c: max(0, min(displayCols - 1, focusCell.c + dc)))
            if shift { extendSelection(to: f) } else { setSelection(anchor: f, focus: f) }
            scrollIntoView(f.r, f.c)
        }
        if e.keyCode == 53 { // Esc
            setSelection(anchor: focusCell, focus: focusCell)
            return true
        }
        if let sk = e.specialKey {
            switch sk {
            case .upArrow: move(cmd ? -focusCell.r : -1, 0); return true
            case .downArrow: move(cmd ? displayRows : 1, 0); return true
            case .leftArrow: move(0, cmd ? -focusCell.c : -1); return true
            case .rightArrow: move(0, cmd ? displayCols : 1); return true
            case .pageUp: move(-page, 0); return true
            case .pageDown: move(page, 0); return true
            case .home: move(cmd ? -focusCell.r : 0, -focusCell.c); return true
            case .end: move(cmd ? displayRows : 0, displayCols); return true
            case .tab: move(0, 1); return true
            case .backTab: move(0, -1); return true
            case .carriageReturn, .enter, .newline:
                if cmd { onSubmit?(); return true }
                startEdit(focusCell.r, focusCell.c); return true
            case .f2: startEdit(focusCell.r, focusCell.c); return true
            case .delete, .deleteForward:
                if cmd { deleteSelectedRows() } else if editable { setNull() }
                return true
            default: break
            }
        }
        if cmd || mods.contains(.control) { return false }
        // 直接打字开始编辑：把这次按键交给编辑框（兼容中文输入法组字）
        if let ch = e.characters, let u = ch.unicodeScalars.first, !CharacterSet.controlCharacters.contains(u), editable {
            let (r, c) = dataIndex(focusCell.r, focusCell.c)
            guard colEditable(c), model.rowState(r) != .deleted else { NSSound.beep(); return true }
            startEdit(focusCell.r, focusCell.c, initial: "")
            if let fe = editor?.currentEditor() as? NSTextView { fe.keyDown(with: e) }
            return true
        }
        return false
    }

    // MARK: 编辑

    public func startEdit(_ dr: Int, _ dc: Int, initial: String? = nil) {
        guard dr < displayRows, dc < displayCols else { return }
        let (r, c) = dataIndex(dr, dc)
        guard cellEditable(r, c), model.rowState(r) != .deleted else { return }
        cancelEdit()
        let v = model.value(r, c)
        let col = model.columns[c]
        if initial == nil && CellText.needsPanel(v, kind: col.kind) { openValuePanel(dr, dc); return }
        let f: NSTextField
        if let opts = enums[col.fieldName], !opts.isEmpty {
            let cb = NSComboBox()
            cb.addItems(withObjectValues: opts)
            cb.completes = true
            cb.numberOfVisibleItems = 12
            f = cb
        } else {
            f = NSTextField()
        }
        let start: String = initial ?? ((v.isNull || v == GridModel.defaultValue) ? "" : CellText.plain(v))
        f.stringValue = start
        f.font = Theme.gridFont
        f.isBordered = true
        f.bezelStyle = .squareBezel
        f.focusRingType = .none
        f.cell?.isScrollable = true
        f.cell?.wraps = false
        let delegate = GridEditorDelegate(grid: self)
        f.delegate = delegate
        objc_setAssociatedObject(f, &GridEditorDelegate.key, delegate, .OBJC_ASSOCIATION_RETAIN)
        editor = f
        editing = (dr, dc)
        canvas.addSubview(f)
        positionEditor()
        canvas.window?.makeFirstResponder(f)
        if initial == nil, let fe = f.currentEditor() { fe.selectAll(nil) } else if let fe = f.currentEditor() {
            fe.selectedRange = NSRange(location: (fe.string as NSString).length, length: 0)
        }
        canvas.needsDisplay = true
        // 编辑开始时取核心的编辑文本（扩展编码的单元格，例如 $ext）
        if initial == nil, CellText.isSpecial(v) {
            Task { @MainActor [weak self, weak f] in
                guard let r = try? await Core.shared.call("grid.cell_text", ["value": v, "kind": JSON(col.kind)]),
                      let self, let f, self.editor === f, let t = r["text"].string else { return }
                f.stringValue = t
                f.currentEditor()?.selectAll(nil)
            }
        }
    }

    private func positionEditor() {
        guard let f = editor, let (dr, dc) = editing else { return }
        let rect = cellRect(dr, dc)
        f.frame = NSRect(x: rect.minX, y: rect.minY, width: max(rect.width, Theme.s(160)), height: rect.height).insetBy(dx: -1, dy: -1)
    }

    /// 提交编辑；move 为移动方向（回车下移、Tab 右移）。
    func commitEdit(move: (Int, Int)? = nil) {
        guard let f = editor, let (dr, dc) = editing else { return }
        let text = f.stringValue
        editor = nil
        editing = nil
        f.delegate = nil
        f.removeFromSuperview()
        let (r, c) = dataIndex(dr, dc)
        applyText(text, r, c)
        if let (mr, mc) = move {
            let t = (r: max(0, min(displayRows - 1, dr + mr)), c: max(0, min(displayCols - 1, dc + mc)))
            setSelection(anchor: t, focus: t)
            scrollIntoView(t.r, t.c)
        }
        canvas.needsDisplay = true
        canvas.window?.makeFirstResponder(canvas)
    }

    public func cancelEdit() {
        guard let f = editor else { return }
        editor = nil
        editing = nil
        f.delegate = nil
        f.removeFromSuperview()
        canvas.needsDisplay = true
        if canvas.window?.firstResponder == nil || canvas.window?.firstResponder is NSTextView { canvas.window?.makeFirstResponder(canvas) }
    }

    /// 编辑文本 → 提交用的值：普通类型先按文本生效，再用核心 grid.parse_value 校正（十六进制、JSON、扩展类型）。
    private func applyText(_ text: String, _ r: Int, _ c: Int) {
        let cur = model.value(r, c)
        let col = model.columns[c]
        let was: String? = (cur.isNull || cur == GridModel.defaultValue) ? nil : CellText.plain(cur)
        if text == was { return }
        if was == nil && text.isEmpty && enums[col.fieldName] == nil { return }
        let plainKinds: Set<String> = ["string", "text", "int", "decimal", "float", "date", "datetime", "time", "year", "enum", "set", "bool", "other", "bit"]
        let optimistic = plainKinds.contains(col.kind) && !CellText.isSpecial(model.original(r, c))
        if optimistic { setValue(r, c, .string(text)) }
        let nullable = self.nullable[col.fieldName] ?? col.nullable
        let orig = model.original(r, c)
        Task { @MainActor [weak self] in
            do {
                let res = try await Core.shared.call("grid.parse_value", ["text": JSON(text), "kind": JSON(col.kind), "nullable": JSON(nullable), "orig": orig])
                guard let self else { return }
                let v = res["value"]
                if !optimistic || v != .string(text) { self.setValue(r, c, v, record: !optimistic) }
            } catch {
                guard let self else { return }
                if optimistic { self.model.set(r, c, cur, record: false); self.cellChanged(r, c) }
                Toast.error(error, in: self.window)
            }
        }
    }

    /// 自测用：直接改一个格子（数据坐标），与编辑后的效果相同
    func selfTestSet(_ r: Int, _ c: Int, _ v: JSON) { setValue(r, c, v) }

    private func setValue(_ r: Int, _ c: Int, _ v: JSON, record: Bool = true) {
        guard cellEditable(r, c) else { return }
        model.set(r, c, v, record: record)
        cellChanged(r, c)
    }

    private func cellChanged(_ r: Int, _ c: Int) {
        specialCache[r &* 4096 &+ c] = nil
        canvas.needsDisplay = true
        emitChanged()
    }

    public func setNull() {
        guard editable else { return }
        for (r, c) in selectedCells() {
            let col = model.columns[c]
            let nn = (nullable[col.fieldName] ?? col.nullable) == false
            setValue(r, c, nn ? .string("") : .null)
        }
    }

    public func setDefault() {
        guard editable, !docMode else { return }
        for (r, c) in selectedCells() { setValue(r, c, GridModel.defaultValue) }
    }

    /// 文档类结果：删除字段（提交时 $unset / 不写这个字段）
    public func deleteField() {
        guard editable, docMode, dataModel != "keyvalue" else { return }
        for (r, c) in selectedCells() { setValue(r, c, GridModel.noneValue) }
    }

    private func revertSelected() {
        for (r, c) in selectedCells() { model.revertCell(r, c) }
        canvas.needsDisplay = true
        emitChanged()
    }

    public func undo() {
        cancelEdit()
        guard let (r, c) = model.undo() else { NSSound.beep(); return }
        if let (dr, dc) = displayIndex(dataRow: r, dataCol: c) { setSelection(anchor: (dr, dc), focus: (dr, dc)); scrollIntoView(dr, dc) }
        cellChanged(r, c)
    }

    @discardableResult
    public func addRow(copyFrom: Int? = nil) -> Int {
        guard editable else { return -1 }
        commitEdit()
        let r = model.addRow(copyFrom: copyFrom, keyCols: keyCols, blank: docMode ? GridModel.noneValue : GridModel.defaultValue)
        recompute()
        if let (dr, dc) = displayIndex(dataRow: r, dataCol: visCols.first ?? 0) {
            setSelection(anchor: (dr, dc), focus: (dr, dc))
            scrollIntoView(dr, dc)
        }
        emitChanged()
        return r
    }

    public func deleteSelectedRows() {
        guard editable else { return }
        commitEdit()
        model.toggleDelete(selectedRowList())
        recompute()
        emitChanged()
    }

    // MARK: 复制粘贴

    /// 复制选区：经核心 grid.copy 生成多种格式（TSV、CSV、JSON、INSERT、UPDATE、Markdown、WHERE）。
    public func copySelection(_ format: String) {
        let (rs, cs) = selectedRowsCols()
        guard !rs.isEmpty, !cs.isEmpty else { return }
        let rows: [JSON] = rs.map { r in .array(cs.map { model.value(r, $0) }) }
        if docMode && format == "json" {
            let docs = Cells.rowsToDocs(columns: cs.map { ["name": JSON(model.columns[$0].fieldName)] }, rows: rows)
            Clipboard.copy(docs.pretty())
            Toast.show(tr("grid.copied", n: rs.count), in: window)
            return
        }
        let keyIdx = keyCols.map { k in model.columns.firstIndex { $0.fieldName == k } }
        let keyRows: [JSON] = rs.map { r in .array(keyIdx.map { $0 == nil ? .null : model.original(r, $0!) }) }
        // language 决定 insert / update / where 的引号与字面量（§8.9）；dialect 给旧核心兜底
        // key_columns：键列的描述（至少带 kind），UPDATE 条件里数值键不加引号（§8.9）；不在结果里的键列按字符串
        let keyColumns: [JSON] = keyIdx.enumerated().map { i, c in c.map { model.columns[$0].raw } ?? ["name": JSON(keyCols[i]), "kind": "string"] }
        var p: JSON = ["format": JSON(format), "columns": .array(cs.map { model.columns[$0].raw }), "rows": .array(rows),
                       "language": JSON(language), "dialect": JSON(dialectOf(language)), "key": JSON(keyCols), "key_rows": .array(keyRows),
                       "key_columns": .array(keyColumns)]
        if let t = tableName { p["table"] = JSON(t) }
        if let d = dbName { p["db"] = JSON(d) }
        let n = rs.count
        let win = window
        Task { @MainActor in
            do {
                let r = try await Core.shared.call("grid.copy", p)
                Clipboard.copy(r["text"].str)
                Toast.show(tr("grid.copied", n: n), in: win)
            } catch {
                if format == "tsv" {
                    Clipboard.copy(CellText.toTSV(rows.map { $0.arrayValue.map { CellText.plain($0) } }))
                    Toast.show(tr("grid.copied", n: n), in: win)
                } else {
                    Toast.error(error, in: win)
                }
            }
        }
    }

    private func filterByFocused() {
        guard let (r, c) = focusedDataCell else { return }
        let col = model.columns[c]
        switch dataModel {
        case "document": onFilter?(GridFilter.document(col.fieldName, model.value(r, c))); return
        case "search": onFilter?(GridFilter.search(col.fieldName, model.value(r, c))); return
        case "keyvalue": return
        default: break
        }
        let p: JSON = ["format": "where", "columns": [col.raw], "rows": [.array([model.value(r, c)])], "language": JSON(language), "dialect": JSON(dialectOf(language))]
        Task { @MainActor [weak self] in
            do {
                let res = try await Core.shared.call("grid.copy", p)
                self?.onFilter?(res["text"].str)
            } catch { Toast.error(error, in: self?.window) }
        }
    }

    /// 从 Excel / 表格粘贴：经核心 grid.parse_paste 解析；超出现有行时追加新行；单个值粘到选区时填满选区。
    public func pasteFromClipboard() {
        guard editable, let text = Clipboard.string, !text.isEmpty else { return }
        Task { @MainActor [weak self] in
            var data: [[JSON]]
            do {
                let r = try await Core.shared.call("grid.parse_paste", ["text": JSON(text)])
                data = r["rows"].arrayValue.map { $0.arrayValue }
            } catch {
                data = CellText.parseTSV(text).map { $0.map { JSON($0) } }
            }
            self?.paste(data)
        }
    }

    private func paste(_ data: [[JSON]]) {
        guard !data.isEmpty, let g = ranges.last else { return }
        commitEdit()
        // 文档的特殊类型（$ext）与 $json 格子保持类型：经核心 grid.parse_value 按原值的类型转换，不合法的跳过并计数
        var typed: [(Int, Int, String, JSON)] = []
        func put(_ r: Int, _ c: Int, _ v: JSON) {
            let cur = model.value(r, c)
            if docMode, case .object(let o) = cur, o["$ext"] != nil || o["$json"] != nil, case .string(let text) = v {
                typed.append((r, c, text, cur))
            } else {
                setValue(r, c, v)
            }
        }
        if data.count == 1, data[0].count == 1, g.r1 > g.r0 || g.c1 > g.c0 {
            for (r, c) in selectedCells() { put(r, c, data[0][0]) }
            pasteTyped(typed)
            return
        }
        let dr0 = g.r0, dc0 = g.c0
        for (i, row) in data.enumerated() {
            var dr = dr0 + i
            if !transposed && dr >= displayRows {
                let nr = model.addRow(keyCols: keyCols, blank: docMode ? GridModel.noneValue : GridModel.defaultValue)
                recompute()
                dr = nr
            }
            guard dr < displayRows else { break }
            for (j, v) in row.enumerated() {
                let dc = dc0 + j
                guard dc < displayCols else { break }
                let (r, c) = dataIndex(dr, dc)
                put(r, c, v)
            }
        }
        pasteTyped(typed)
        let maxW = data.map { $0.count }.max() ?? 1
        setSelection(anchor: (dr0, dc0), focus: (min(displayRows - 1, dr0 + data.count - 1), min(displayCols - 1, dc0 + maxW - 1)))
        Toast.show(tr("grid.pasted", n: data.count), in: window)
    }

    /// 粘贴到有类型的文档格子：逐个按原值的类型转换（ObjectId、日期、数字类型、$json），转换不了的跳过
    private func pasteTyped(_ cells: [(Int, Int, String, JSON)]) {
        guard !cells.isEmpty else { return }
        Task { @MainActor [weak self] in
            var skipped = 0
            for (r, c, text, cur) in cells {
                guard let self else { return }
                let col = self.model.columns[c]
                if let res = try? await Core.shared.call("grid.parse_value", ["text": JSON(text), "kind": JSON(col.kind), "nullable": true, "orig": cur]) {
                    self.setValue(r, c, res["value"])
                } else {
                    skipped += 1
                }
            }
            if skipped > 0 { Toast.show(tr("grid.pasteSkipped", n: skipped), kind: "error", in: self?.window) }
        }
    }

    // MARK: 值面板

    public func openValuePanel(_ dr: Int, _ dc: Int) {
        guard dr < displayRows, dc < displayCols, let win = window else { return }
        let (r, c) = dataIndex(dr, dc)
        let col = model.columns[c]
        let canEdit = colEditable(c) && model.rowState(r) != .deleted
        let full: (() async throws -> JSON)? = (loadFull != nil && r < model.n0) ? { [weak self] in try await self?.loadFull?(r, c) ?? .null } : nil
        ValuePanel.present(on: win, column: col, value: model.value(r, c), editable: canEdit, loadFull: full) { [weak self] v in
            self?.setValue(r, c, v)
        }
    }

    // 第一响应者：画布
    public override var acceptsFirstResponder: Bool { false }
    public func focus() { window?.makeFirstResponder(canvas) }
}

// MARK: - 画布与滚动

final class GridClipView: NSClipView {
    var onScroll: (() -> Void)?
    var onFrame: (() -> Void)?
    override func setBoundsOrigin(_ newOrigin: NSPoint) {
        super.setBoundsOrigin(newOrigin)
        onScroll?()
    }
    override func setFrameSize(_ newSize: NSSize) {
        super.setFrameSize(newSize)
        onFrame?()
    }
}

final class GridCanvas: NSView {
    weak var grid: DataGridView?
    override var isFlipped: Bool { true }
    override var isOpaque: Bool { true }
    override var acceptsFirstResponder: Bool { true }
    // 焦点变化时重画（嵌入的只读表格只在有焦点时画选区）
    override func becomeFirstResponder() -> Bool { needsDisplay = true; return super.becomeFirstResponder() }
    override func resignFirstResponder() -> Bool { needsDisplay = true; return super.resignFirstResponder() }

    override func draw(_ dirtyRect: NSRect) {
        guard let g = grid, let ctx = NSGraphicsContext.current?.cgContext else { return }
        g.draw(dirtyRect, in: ctx)
    }

    override func scrollWheel(with event: NSEvent) { grid?.scroll.scrollWheel(with: event) }
    override func mouseDown(with event: NSEvent) { grid?.mouseDown(event, convert(event.locationInWindow, from: nil)) }
    override func mouseDragged(with event: NSEvent) { grid?.mouseDragged(event, convert(event.locationInWindow, from: nil)) }
    override func mouseUp(with event: NSEvent) { grid?.mouseUp(event, convert(event.locationInWindow, from: nil)) }
    override func menu(for event: NSEvent) -> NSMenu? { grid?.menu(for: event, at: convert(event.locationInWindow, from: nil)) }
    override func keyDown(with event: NSEvent) { if grid?.keyDown(event) != true { super.keyDown(with: event) } }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.mouseMoved, .activeInKeyWindow, .inVisibleRect], owner: self))
    }
    override func mouseMoved(with event: NSEvent) {
        let p = convert(event.locationInWindow, from: nil)
        if let c = grid?.cursorFor(p) { c.set() } else { NSCursor.arrow.set() }
    }

    @objc func copy(_ sender: Any?) { grid?.copySelection("tsv") }
    @objc func paste(_ sender: Any?) { grid?.pasteFromClipboard() }
    @objc override func selectAll(_ sender: Any?) { grid?.selectAll() }
    @objc func undo(_ sender: Any?) { grid?.undo() }
    @objc func delete(_ sender: Any?) { grid?.setNull() }

    @objc func validateMenuItem(_ item: NSMenuItem) -> Bool {
        guard let g = grid else { return false }
        switch item.action {
        case #selector(paste(_:)), #selector(delete(_:)): return g.editable
        case #selector(undo(_:)): return g.model.hasChanges
        default: return true
        }
    }
}

/// 单元格编辑框的按键：回车下移、Tab 右移、Esc 取消。
final class GridEditorDelegate: NSObject, NSTextFieldDelegate, NSComboBoxDelegate {
    nonisolated(unsafe) static var key = 0
    weak var grid: DataGridView?
    private var done = false
    init(grid: DataGridView) { self.grid = grid }

    func control(_ control: NSControl, textView: NSTextView, doCommandBy sel: Selector) -> Bool {
        guard let g = grid else { return false }
        let shift = NSApp.currentEvent?.modifierFlags.contains(.shift) ?? false
        switch sel {
        case #selector(NSResponder.insertNewline(_:)):
            if NSApp.currentEvent?.modifierFlags.contains(.command) == true { done = true; g.commitEdit(); g.onSubmit?(); return true }
            done = true; g.commitEdit(move: (shift ? -1 : 1, 0)); return true
        case #selector(NSResponder.insertTab(_:)): done = true; g.commitEdit(move: (0, 1)); return true
        case #selector(NSResponder.insertBacktab(_:)): done = true; g.commitEdit(move: (0, -1)); return true
        case #selector(NSResponder.cancelOperation(_:)): done = true; g.cancelEdit(); return true
        default: return false
        }
    }

    func controlTextDidEndEditing(_ obj: Notification) {
        if !done { done = true; grid?.commitEdit() }
    }
}
