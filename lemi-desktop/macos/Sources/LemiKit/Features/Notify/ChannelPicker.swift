import AppKit

/// 通知渠道（当前空间）：渠道清单与渠道类型描述的缓存，备份计划、健康检查选渠道时共用（网页版 notify/store.ts）。
@MainActor final class NotifyChannels {
    static let shared = NotifyChannels()
    private(set) var list: [JSON] = []
    private(set) var kinds: [JSON] = []
    private(set) var events: [JSON] = []
    private(set) var systemSMTP = false
    private var loadedKey = ""

    func load(_ server: String, _ ws: String, force: Bool = false) async throws {
        let key = server + "/" + ws
        if !force && loadedKey == key { return }
        async let k = API.get(server, "/workspaces/\(ws)/notify/kinds")
        async let c = API.get(server, "/workspaces/\(ws)/notify/channels")
        let (kr, cr) = try await (k, c)
        kinds = kr["kinds"].arrayValue
        events = kr["events"].arrayValue
        systemSMTP = kr["system_smtp"].boolValue
        list = cr["channels"].arrayValue
        loadedKey = key
    }

    func invalidate() { loadedKey = "" }
    func kind(_ id: String) -> JSON { kinds.first { $0["id"].str == id } ?? .null }
    func byID(_ id: String) -> JSON { list.first { $0["id"].str == id } ?? .null }

    static func name(_ k: JSON) -> String {
        L10n.lang == "en" ? (k["name_en"].string.flatMap { $0.isEmpty ? nil : $0 } ?? k["name"].str) : k["name"].str
    }
}

/// 选择通知渠道（多选）：按钮显示已选渠道，点开是带勾选的菜单；没有渠道时提示去设置里添加。
final class ChannelPickerButton: NSButton {
    private let server: String, workspace: String
    private(set) var selected: [String]
    var onChange: (() -> Void)?

    init(server: String, workspace: String, selected: [String]) {
        self.server = server
        self.workspace = workspace
        self.selected = selected
        super.init(frame: .zero)
        bezelStyle = .rounded
        font = Theme.font
        target = self
        action = #selector(open)
        image = Icons.image("chevron-down", size: Theme.s(11))
        imagePosition = .imageTrailing
        refreshTitle()
        Task { @MainActor [weak self] in
            guard let self else { return }
            try? await NotifyChannels.shared.load(self.server, self.workspace)
            self.refreshTitle()
        }
    }
    required init?(coder: NSCoder) { fatalError() }

    private func refreshTitle() {
        let names = selected.map { NotifyChannels.shared.byID($0)["name"].string ?? $0 }
        title = names.isEmpty ? tr("notify.none") : names.joined(separator: "、")
        toolTip = title
    }

    @objc private func open() {
        let m = NSMenu()
        let list = NotifyChannels.shared.list
        if list.isEmpty {
            m.addItem(menuItem(tr("notify.noChannels"), enabled: false))
        }
        for c in list {
            let id = c["id"].str
            let kindName = NotifyChannels.name(NotifyChannels.shared.kind(c["kind"].str))
            let it = menuItem(c["name"].str + (kindName.isEmpty ? "" : "  · " + kindName), checked: selected.contains(id)) { [weak self] in
                guard let self else { return }
                if let i = self.selected.firstIndex(of: id) { self.selected.remove(at: i) } else { self.selected.append(id) }
                self.refreshTitle()
                self.onChange?()
            }
            if !c["enabled"].boolValue { it.attributedTitle = NSAttributedString(string: it.title, attributes: [.foregroundColor: NSColor.tertiaryLabelColor, .font: Theme.font]) }
            m.addItem(it)
        }
        m.popUp(positioning: nil, at: NSPoint(x: 0, y: bounds.height + 2), in: self)
    }
}
