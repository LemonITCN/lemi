import AppKit

/// 对象树的节点：服务器 → 工作空间 → （文件夹）→ 连接 → /nav 通用对象树（docs/drivers.md §3）。
class TreeNode: NSObject {
    weak var parent: TreeNode?
    /// nil 表示还没加载
    var children: [TreeNode]?
    var loading = false
    var error: String?
    var key: String { "" }
    var server: String { "" }
    var title: String { "" }
    var expandable: Bool { false }
}

final class ServerNode: TreeNode {
    let id: String
    init(_ id: String) { self.id = id }
    override var key: String { "s:" + id }
    override var server: String { id }
    var info: ServerInfo? { Store.shared.server(id) }
    override var title: String { info?.name ?? id }
    override var expandable: Bool { true }
}

final class WorkspaceNode: TreeNode {
    let sid: String, ws: String
    init(_ s: String, _ w: String) { sid = s; ws = w }
    override var key: String { "w:\(sid):\(ws)" }
    override var server: String { sid }
    override var title: String { Store.shared.server(sid)?.workspace(ws)?.name ?? ws }
    override var expandable: Bool { true }
}

final class FolderNode: TreeNode {
    let sid: String, ws: String, name: String
    init(_ s: String, _ w: String, _ n: String) { sid = s; ws = w; name = n }
    override var key: String { "f:\(sid):\(ws):\(name)" }
    override var server: String { sid }
    override var title: String { name }
    override var expandable: Bool { true }
}

final class ConnNode: TreeNode {
    let sid: String, ws: String, connId: String
    init(_ s: String, _ w: String, _ c: String) { sid = s; ws = w; connId = c }
    override var key: String { "c:\(sid):\(connId)" }
    override var server: String { sid }
    var conn: Conn? { Store.shared.server(sid)?.conn(connId) }
    override var title: String { conn?.name ?? connId }
    override var expandable: Bool { true }
}

final class NavNode: TreeNode {
    let sid: String, ws: String, connId: String
    let node: JSON
    init(_ s: String, _ w: String, _ c: String, _ n: JSON) { sid = s; ws = w; connId = c; node = n }
    override var key: String { "n:\(sid):\(connId):" + node["key"].str }
    override var server: String { sid }
    override var title: String { node["name"].str }
    override var expandable: Bool { node["expandable"].boolValue }
    var kind: String { node["kind"].str }
    var actions: [String] { node["actions"].stringArray }
    var ref: JSON { node["ref"] }
    var path: JSON { node["path"] }
    var db: String { ref["db"].string ?? path[0].str }
    var catalog: String { ref["catalog"].str }
    var objectName: String { ref["table"].string ?? node["name"].str }
    var objectType: String { ref["type"].string ?? kind }
    /// 下一页游标（Redis 键、超大库）
    var nextCursor = ""
    /// 取下一层时带给服务端的名称过滤（非关系库，例如 Redis 的键模式）；与过滤框不同时展开着的会重新取
    var navFilter = ""

    /// 显示的名称：分组文件夹按 group 取本地化名称（同网页版 lib/nav.ts groupKey），其余用 name。
    var label: String {
        let g = node["group"].str
        if let conn = conn, let l = DriverUIRegistry.label(conn.driver, node) { return l }
        guard kind == "folder", !g.isEmpty else { return title }
        let k = NavNode.legacyGroups.contains(g) ? "explorer." + g : "explorer.group." + g
        return L10n.has(k) ? tr(k) : title
    }
    private static let legacyGroups: Set<String> = ["tables", "views", "procedures", "functions", "triggers", "events"]

    /// 灰色附注：分组为对象数，库为大小，其余为服务端给的附注（同网页版 metaText）。
    var meta: String {
        if kind == "folder" { return node["count"].isNull ? node["detail"].str : node["count"].str }
        if kind == "database" || kind == "catalog" {
            let b = node["size_bytes"].double ?? 0
            return b > 0 ? Format.bytes(b) : node["detail"].str
        }
        return node["detail"].str
    }

    /// 图标：服务端给的图标名在图标集里就用它，否则按节点类型取（同网页版 nodeIcon）。
    var iconName: String {
        let ic = node["icon"].str
        if !ic.isEmpty && Icons.has(ic) { return ic }
        return NavNode.kindIcons[kind] ?? "page-empty"
    }
    private static let kindIcons: [String: String] = [
        "catalog": "catalog", "database": "database", "folder": "folder", "table": "table", "view": "view", "matview": "matview",
        "partition": "partition", "procedure": "procedure", "function": "function", "trigger": "trigger", "event": "event",
        "sequence": "sequence", "type": "datatype", "extension": "extension", "collection": "collection", "gridfs": "gridfs",
        "index": "index", "datastream": "datastream", "alias": "link", "template": "template", "key": "key", "column": "column",
        "user": "user", "role": "shield",
    ]

    /// 系统库 / 系统对象（淡色显示）
    var isSystem: Bool { node["system"].boolValue }
}

/// 「加载更多」
final class MoreNode: TreeNode {
    override var title: String { tr("mac.tree.loadMore") }
}

/// 提示行（需要登录、加载失败等）。
final class InfoNode: TreeNode {
    let text: String
    let isError: Bool
    let action: (() -> Void)?
    init(_ t: String, error: Bool = false, action: (() -> Void)? = nil) { text = t; isError = error; self.action = action }
    override var title: String { text }
}

/// 对象树的一行。手动排版：色条、图标、名称、补充说明在左，徽标、状态点、加载圈靠右；
/// 名称优先完整显示，放不下时先截断补充说明，再截断名称（自动布局下名称会被挤成「ap…」）。
final class TreeCell: NSTableCellView {
    private let strip = ColorView()
    private let icon = NSImageView()
    private let name = NSTextField.label("", font: Theme.font)
    private let detail = NSTextField.label("", font: Theme.smallFont, color: .tertiaryLabelColor)
    private var badgeViews: [NSView] = []
    private let dot = Dot(color: .clear, size: 7)
    private let spin = spinner()

    init() {
        super.init(frame: .zero)
        strip.cornerRadius = 1.5
        // Dot 自带宽高约束，这里改用frame排版
        dot.translatesAutoresizingMaskIntoConstraints = true
        for v in [strip, icon, name, detail, dot, spin] as [NSView] { addSubview(v) }
        // 挂到出口上：VoiceOver 读行名、选中行反白都靠它
        textField = name
        imageView = icon
    }
    required init?(coder: NSCoder) { fatalError() }

    /// 选中行（强调色底）时补充说明也跟着反白（系统只处理 textField 出口）。
    override var backgroundStyle: NSView.BackgroundStyle {
        didSet { detail.cell?.backgroundStyle = backgroundStyle }
    }

    private func addBadge(_ v: NSView) {
        addSubview(v)
        badgeViews.append(v)
    }

    override func layout() {
        super.layout()
        let h = bounds.height
        var x: CGFloat = 0
        if !strip.isHidden {
            let sh = Theme.s(14)
            strip.frame = NSRect(x: 0, y: floor((h - sh) / 2), width: 3, height: sh)
            x = 8
        }
        let isz = Theme.s(16)
        icon.frame = NSRect(x: x, y: floor((h - isz) / 2), width: isz, height: isz)
        x += isz + 5
        var right = bounds.width - 6
        if !spin.isHidden {
            let s: CGFloat = 16
            right -= s
            spin.frame = NSRect(x: right, y: floor((h - s) / 2), width: s, height: s)
            right -= 5
        }
        if !dot.isHidden {
            right -= 7
            dot.frame = NSRect(x: right, y: floor((h - 7) / 2), width: 7, height: 7)
            right -= 6
        }
        for b in badgeViews.reversed() {
            let s = b.intrinsicContentSize
            let w = max(0, s.width), bh = max(0, s.height)
            right -= w
            b.frame = NSRect(x: right, y: floor((h - bh) / 2), width: w, height: bh)
            right -= 4
        }
        right -= 2
        // 文本框的固有尺寸按对齐矩形算（不含左右各约 2pt 的内边距），frame 要用 frame(forAlignmentRect:) 换回去，否则恰好放得下的名字也会被截断
        let ns = name.intrinsicContentSize
        let nameW = max(0, min(ceil(ns.width), right - x))
        name.frame = name.frame(forAlignmentRect: NSRect(x: x, y: floor((h - ns.height) / 2), width: nameW, height: ns.height))
        // 补充说明与名称基线对齐
        let baseline = name.alignmentRect(forFrame: name.frame).maxY - name.firstBaselineOffsetFromTop
        x += nameW + 6
        if detail.stringValue.isEmpty || right - x < 24 {
            detail.isHidden = true
        } else {
            detail.isHidden = false
            let ds = detail.intrinsicContentSize
            detail.frame = detail.frame(forAlignmentRect: NSRect(x: x, y: round(baseline + detail.firstBaselineOffsetFromTop - ds.height), width: min(ceil(ds.width), right - x), height: ds.height))
        }
    }

    func configure(_ n: TreeNode) {
        strip.isHidden = true
        badgeViews.forEach { $0.removeFromSuperview() }
        badgeViews = []
        dot.isHidden = true
        dot.toolTip = nil
        detail.stringValue = ""
        name.font = Theme.font
        name.textColor = .labelColor
        icon.contentTintColor = .secondaryLabelColor
        toolTip = nil
        spin.isHidden = !n.loading
        if n.loading { spin.startAnimation(nil) } else { spin.stopAnimation(nil) }
        switch n {
        case let s as ServerNode:
            let info = s.info
            icon.image = Icons.image(info?.isLocal == true ? "monitor" : "server", size: Theme.s(15))
            name.stringValue = s.title
            name.font = Theme.boldFont
            dot.isHidden = false
            dot.color = Sidebar.stateColor(info?.state ?? "")
            dot.toolTip = Sidebar.stateText(info)
            if let u = info?.user["display_name"].string ?? info?.user["username"].string, info?.isLocal == false { detail.stringValue = u }
            if info?.isLocal == true, Store.shared.service["enabled"].boolValue { addBadge(Badge(tr("service.title"), color: Palette.color("success"))) }
        case let w as WorkspaceNode:
            icon.image = Icons.image("board", size: Theme.s(15))
            name.stringValue = w.title
            if let role = Store.shared.server(w.sid)?.workspace(w.ws)?.myRole, !role.isEmpty { detail.stringValue = tr("settings.roles." + role) }
        case let f as FolderNode:
            icon.image = Icons.image("folder", size: Theme.s(15))
            name.stringValue = f.name
        case let c as ConnNode:
            let conn = c.conn
            let fileBased = Store.shared.server(c.sid)?.driver(conn?.driver ?? "")?.fileBased ?? false
            icon.image = Icons.image(Icons.driverIcon(conn?.driver ?? "", fileBased: fileBased), size: Theme.s(15))
            name.stringValue = c.title
            if let color = conn?.color, !color.isEmpty, let nc = NSColor(hex: color) { strip.isHidden = false; strip.color = nc }
            if conn?.isProd == true { strip.isHidden = false; strip.color = Palette.color("prod_border") }
            if let env = conn?.env, !env.isEmpty {
                let col = env == "prod" ? Palette.color("danger") : (env == "test" ? Palette.color("env_test") : Palette.color("env_dev"))
                addBadge(Badge(tr("explorer.env." + env), color: col))
            }
            if conn?.raw["local_only"].boolValue == true {
                let b = Badge(tr("conn.local_only"))
                b.toolTip = tr("conn.local_only_help")
                addBadge(b)
            }
            if conn?.readOnly == true || conn?.access == "read" {
                let l = NSImageView(image: Icons.image("lock", size: Theme.s(11)))
                l.contentTintColor = .tertiaryLabelColor
                addBadge(l)
            }
            if let h = Store.shared.server(c.sid)?.health[c.ws]?[c.connId] {
                dot.isHidden = false
                dot.color = Palette.color("health." + (h["status"].str == "up" ? "up" : (h["status"].str == "down" ? "down" : (h["status"].str == "partial" ? "partial" : "none"))))
                dot.toolTip = h["error"].string ?? (h["latency_ms"].int.map { "\($0) ms" })
            }
            // 本机文件连接悬停显示文件路径
            let path = conn.map { LocalSQLite.isLocalFile($0) ? $0.params["path"].str : "" } ?? ""
            toolTip = [path, conn?.raw["notes"].str ?? ""].filter { !$0.isEmpty }.joined(separator: "\n").nilIfEmpty
        case let v as NavNode:
            icon.image = Icons.image(v.iconName, size: Theme.s(v.kind == "database" || v.kind == "catalog" ? 15 : 14))
            name.stringValue = v.label
            if v.isSystem { name.textColor = .secondaryLabelColor }
            // 叶子节点：注释在前、附注在后；容器：只显示附注（对象数、大小）
            let comment = v.expandable ? "" : v.node["comment"].str
            detail.stringValue = [comment, v.meta].filter { !$0.isEmpty }.joined(separator: "  ")
            if !v.node["badge"].str.isEmpty { addBadge(Badge(v.node["badge"].str)) }
            toolTip = v.expandable ? nil : (v.node["comment"].str.isEmpty ? v.title : v.node["comment"].str)
        case is MoreNode:
            icon.image = Icons.image("more", size: Theme.s(14))
            name.stringValue = n.title
            name.textColor = Palette.color("accent")
        case let i as InfoNode:
            icon.image = Icons.image(i.isError ? "warning" : "info", size: Theme.s(13), color: i.isError ? Palette.color("danger") : nil)
            name.stringValue = i.text
            name.font = Theme.smallFont
            name.textColor = i.isError ? Palette.color("danger") : (i.action != nil ? Palette.color("accent") : .secondaryLabelColor)
            toolTip = i.text
        default:
            name.stringValue = n.title
        }
        if let e = n.error, !(n is InfoNode) { toolTip = e }
        needsLayout = true
    }
}
