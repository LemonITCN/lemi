import AppKit
import UniformTypeIdentifiers

// 通用小控件与布局工具：标签、图标按钮、徽标、「i」说明气泡、闭包菜单、提示条、确认框。

open class FlippedView: NSView {
    open override var isFlipped: Bool { true }
}

/// 自己画背景色的视图（离屏自测用 cacheDisplay 取图，层属性的背景色取不到，所以一律在 draw 里画）。
open class ColorView: FlippedView {
    public var color: NSColor? { didSet { needsDisplay = true } }
    public var borderColor: NSColor? { didSet { needsDisplay = true } }
    public var borderEdges: NSRectEdge? = nil
    public var cornerRadius: CGFloat = 0
    public convenience init(color: NSColor?) { self.init(frame: .zero); self.color = color }
    open override func draw(_ dirtyRect: NSRect) {
        if let c = color {
            c.setFill()
            if cornerRadius > 0 { NSBezierPath(roundedRect: bounds, xRadius: cornerRadius, yRadius: cornerRadius).fill() } else { dirtyRect.fill() }
        }
        if let b = borderColor {
            b.setFill()
            switch borderEdges {
            case .minY?: NSRect(x: 0, y: 0, width: bounds.width, height: 1).fill()
            case .maxY?: NSRect(x: 0, y: bounds.height - 1, width: bounds.width, height: 1).fill()
            case .minX?: NSRect(x: 0, y: 0, width: 1, height: bounds.height).fill()
            case .maxX?: NSRect(x: bounds.width - 1, y: 0, width: 1, height: bounds.height).fill()
            default:
                let p = NSBezierPath(roundedRect: bounds.insetBy(dx: 0.5, dy: 0.5), xRadius: cornerRadius, yRadius: cornerRadius)
                b.setStroke(); p.lineWidth = 1; p.stroke()
            }
        }
    }
}

public extension NSView {
    /// 用 Auto Layout 贴满父视图（可留边距）。
    func pin(_ v: NSView, insets: NSEdgeInsets = NSEdgeInsets()) {
        v.translatesAutoresizingMaskIntoConstraints = false
        if v.superview !== self { addSubview(v) }
        NSLayoutConstraint.activate([
            v.leadingAnchor.constraint(equalTo: leadingAnchor, constant: insets.left),
            v.trailingAnchor.constraint(equalTo: trailingAnchor, constant: -insets.right),
            v.topAnchor.constraint(equalTo: topAnchor, constant: insets.top),
            v.bottomAnchor.constraint(equalTo: bottomAnchor, constant: -insets.bottom),
        ])
    }

    func removeAllSubviews() { subviews.forEach { $0.removeFromSuperview() } }
}

public func hstack(_ views: [NSView], spacing: CGFloat = 6, align: NSLayoutConstraint.Attribute = .centerY) -> NSStackView {
    let s = NSStackView(views: views)
    s.orientation = .horizontal
    s.spacing = spacing
    s.alignment = align
    // fill：多出来的空间给抱紧优先级最低的视图（spacer、可伸缩的主体），而不是留空
    s.distribution = .fill
    return s
}

public func vstack(_ views: [NSView], spacing: CGFloat = 8, align: NSLayoutConstraint.Attribute = .leading) -> NSStackView {
    let s = NSStackView(views: views)
    s.orientation = .vertical
    s.spacing = spacing
    s.alignment = align
    s.distribution = .fill
    return s
}

public func spacer() -> NSView {
    let v = NSView()
    v.setContentHuggingPriority(.init(1), for: .horizontal)
    v.setContentCompressionResistancePriority(.init(1), for: .horizontal)
    return v
}

// MARK: - 标签

public extension NSTextField {
    static func label(_ s: String, font: NSFont = Theme.font, color: NSColor = .labelColor) -> NSTextField {
        let l = NSTextField(labelWithString: s)
        l.font = font
        l.textColor = color
        l.lineBreakMode = .byTruncatingTail
        l.cell?.truncatesLastVisibleLine = true
        return l
    }

    static func secondary(_ s: String) -> NSTextField { label(s, font: Theme.smallFont, color: .secondaryLabelColor) }

    /// 多行自动换行的标签。
    static func wrapping(_ s: String, font: NSFont = Theme.font, color: NSColor = .labelColor, width: CGFloat = 360) -> NSTextField {
        let l = NSTextField(wrappingLabelWithString: s)
        l.font = font
        l.textColor = color
        l.preferredMaxLayoutWidth = width
        l.isSelectable = true
        return l
    }

    static func input(_ value: String = "", placeholder: String = "", secure: Bool = false, width: CGFloat? = nil) -> NSTextField {
        let f: NSTextField = secure ? NSSecureTextField() : NSTextField()
        f.stringValue = value
        f.placeholderString = placeholder
        f.font = Theme.font
        f.bezelStyle = .roundedBezel
        f.lineBreakMode = .byTruncatingTail
        f.cell?.isScrollable = true
        f.cell?.wraps = false
        if let w = width { f.widthAnchor.constraint(equalToConstant: w).isActive = true }
        return f
    }
}

// MARK: - 按钮

/// 带闭包的按钮。
open class Button: NSButton {
    public var handler: (() -> Void)?

    public convenience init(title: String, primary: Bool = false, handler: (() -> Void)? = nil) {
        self.init(frame: .zero)
        self.title = title
        self.bezelStyle = .rounded
        self.font = Theme.font
        self.handler = handler
        self.target = self
        self.action = #selector(fire)
        if primary { keyEquivalent = "\r" }
    }

    @objc func fire() { handler?() }
}

/// 工具栏里的图标按钮：无边框，悬停时浅色底，图标来自核心图标集。
open class IconButton: NSButton {
    public var handler: (() -> Void)?
    public var iconName: String { didSet { updateImage() } }
    public var iconSize: CGFloat { didSet { updateImage() } }
    /// 打开状态（例如筛选栏显示中）
    public var isOn = false { didSet { needsDisplay = true } }
    public var tint: NSColor? { didSet { updateImage() } }
    private var hovering = false

    public init(icon: String, tooltip: String, size: CGFloat = 16, handler: (() -> Void)? = nil) {
        iconName = icon
        iconSize = size
        super.init(frame: NSRect(x: 0, y: 0, width: size + 10, height: size + 8))
        self.handler = handler
        isBordered = false
        bezelStyle = .regularSquare
        imagePosition = .imageOnly
        toolTip = tooltip
        setAccessibilityLabel(tooltip)
        target = self
        action = #selector(fire)
        updateImage()
        translatesAutoresizingMaskIntoConstraints = false
        widthAnchor.constraint(equalToConstant: Theme.s(size + 10)).isActive = true
        heightAnchor.constraint(equalToConstant: Theme.s(size + 8)).isActive = true
    }

    public required init?(coder: NSCoder) { fatalError() }

    private func updateImage() {
        let im = Icons.image(iconName, size: Theme.s(iconSize), color: tint)
        image = im
        contentTintColor = tint == nil ? .secondaryLabelColor : nil
    }

    @objc func fire() { handler?() }

    open override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.mouseEnteredAndExited, .activeInActiveApp, .inVisibleRect], owner: self))
    }
    open override func mouseEntered(with event: NSEvent) { hovering = true; needsDisplay = true }
    open override func mouseExited(with event: NSEvent) { hovering = false; needsDisplay = true }

    open override func draw(_ dirtyRect: NSRect) {
        if (hovering && isEnabled) || isOn || isHighlighted {
            let c: NSColor = isOn ? Palette.color("accent").withAlphaComponent(0.18) : NSColor.labelColor.withAlphaComponent(isHighlighted ? 0.14 : 0.08)
            c.setFill()
            NSBezierPath(roundedRect: bounds.insetBy(dx: 1, dy: 1), xRadius: 5, yRadius: 5).fill()
        }
        super.draw(dirtyRect)
    }
}

/// 下拉菜单按钮（弹出 NSMenu）。
open class MenuButton: NSButton {
    public var menuProvider: (() -> NSMenu)?
    public convenience init(title: String, icon: String? = nil, provider: @escaping () -> NSMenu) {
        self.init(frame: .zero)
        self.title = title
        if let icon { image = Icons.image(icon, size: Theme.s(14)); imagePosition = .imageLeading }
        bezelStyle = .rounded
        font = Theme.font
        menuProvider = provider
        target = self
        action = #selector(show)
    }
    @objc func show() {
        guard let m = menuProvider?() else { return }
        m.popUp(positioning: nil, at: NSPoint(x: 0, y: bounds.height + 4), in: self)
    }
}

// MARK: - 徽标与状态点

public final class Badge: NSView {
    public var text: String { didSet { invalidateIntrinsicContentSize(); needsDisplay = true } }
    public var color: NSColor { didSet { needsDisplay = true } }
    public var filled: Bool

    public init(_ text: String, color: NSColor = .secondaryLabelColor, filled: Bool = false) {
        self.text = text
        self.color = color
        self.filled = filled
        super.init(frame: .zero)
        setContentHuggingPriority(.required, for: .horizontal)
        setContentCompressionResistancePriority(.required, for: .horizontal)
    }
    public required init?(coder: NSCoder) { fatalError() }

    private var attrs: [NSAttributedString.Key: Any] {
        [.font: NSFont.systemFont(ofSize: Theme.s(10), weight: .semibold), .foregroundColor: filled ? NSColor.white : color]
    }
    public override var intrinsicContentSize: NSSize {
        let s = (text as NSString).size(withAttributes: attrs)
        return NSSize(width: ceil(s.width) + Theme.s(8), height: ceil(s.height) + 2)
    }
    public override func draw(_ dirtyRect: NSRect) {
        let r = bounds.insetBy(dx: 0.5, dy: 0.5)
        let p = NSBezierPath(roundedRect: r, xRadius: 3, yRadius: 3)
        if filled {
            color.setFill()
            p.fill()
        } else {
            // 状态色用颜色表的浅底色（success_soft 等），其余按透明度调浅
            (Palette.soft(for: color) ?? color.withAlphaComponent(0.12)).setFill()
            p.fill()
            color.withAlphaComponent(0.6).setStroke()
            p.lineWidth = 0.8
            p.stroke()
        }
        let s = (text as NSString).size(withAttributes: attrs)
        (text as NSString).draw(at: NSPoint(x: (bounds.width - s.width) / 2, y: (bounds.height - s.height) / 2), withAttributes: attrs)
    }
}

public final class Dot: NSView {
    public var color: NSColor { didSet { needsDisplay = true } }
    public init(color: NSColor, size: CGFloat = 7) {
        self.color = color
        super.init(frame: NSRect(x: 0, y: 0, width: size, height: size))
        translatesAutoresizingMaskIntoConstraints = false
        widthAnchor.constraint(equalToConstant: size).isActive = true
        heightAnchor.constraint(equalToConstant: size).isActive = true
    }
    public required init?(coder: NSCoder) { fatalError() }
    public override func draw(_ dirtyRect: NSRect) { color.setFill(); NSBezierPath(ovalIn: bounds).fill() }
}

/// 「i」说明按钮：点开显示说明气泡（界面不铺解释性小字）。
public final class InfoButton: IconButton {
    private let text: String
    public init(_ text: String) {
        self.text = text
        super.init(icon: "info", tooltip: text, size: 13)
        handler = { [weak self] in self?.showPopover() }
    }
    public required init?(coder: NSCoder) { fatalError() }

    private func showPopover() {
        let vc = NSViewController()
        let l = NSTextField.wrapping(text, font: Theme.smallFont, width: 280)
        let box = NSView()
        box.pin(l, insets: NSEdgeInsets(top: 10, left: 12, bottom: 10, right: 12))
        vc.view = box
        let p = NSPopover()
        p.behavior = .transient
        p.contentViewController = vc
        p.show(relativeTo: bounds, of: self, preferredEdge: .maxY)
    }
}

// MARK: - 闭包菜单

/// 菜单项的闭包目标（NSMenuItem 的 target 是弱引用，用 representedObject 持有它）。
public final class ClosureTarget: NSObject {
    let fn: () -> Void
    init(_ fn: @escaping () -> Void) { self.fn = fn }
    @objc func fire(_ sender: Any?) { fn() }
}

/// 带闭包的菜单项。
public func menuItem(_ title: String, icon: String? = nil, key: String = "", mods: NSEvent.ModifierFlags = [.command],
                     enabled: Bool = true, checked: Bool = false, danger: Bool = false, _ handler: (() -> Void)? = nil) -> NSMenuItem {
    let i = NSMenuItem(title: title, action: nil, keyEquivalent: key)
    if let handler {
        let t = ClosureTarget(handler)
        i.representedObject = t
        i.target = t
        i.action = #selector(ClosureTarget.fire(_:))
    }
    i.keyEquivalentModifierMask = mods
    i.isEnabled = enabled && handler != nil
    i.state = checked ? .on : .off
    if let icon, Icons.has(icon) { i.image = Icons.image(icon, size: 14, color: danger ? Palette.color("danger") : nil) }
    if danger { i.attributedTitle = NSAttributedString(string: title, attributes: [.foregroundColor: Palette.color("danger"), .font: NSFont.menuFont(ofSize: 0)]) }
    return i
}

/// 带子菜单的菜单项。
public func submenuItem(_ title: String, icon: String? = nil, _ items: [NSMenuItem]) -> NSMenuItem {
    let i = NSMenuItem(title: title, action: nil, keyEquivalent: "")
    if let icon, Icons.has(icon) { i.image = Icons.image(icon, size: 14) }
    i.submenu = NSMenu(items: items)
    return i
}

public extension NSMenu {
    convenience init(items: [NSMenuItem]) {
        self.init()
        autoenablesItems = false
        for i in items { addItem(i) }
    }

    func heading(_ s: String) {
        if #available(macOS 14.0, *) { addItem(NSMenuItem.sectionHeader(title: s)) } else {
            let i = NSMenuItem(title: s, action: nil, keyEquivalent: "")
            i.isEnabled = false
            addItem(i)
        }
    }
}

// MARK: - 提示与确认

/// 窗口底部短暂出现的提示（不打断操作；错误也就地显示，不弹一连串对话框）。
public enum Toast {
    public static func show(_ text: String, kind: String = "info", in window: NSWindow? = nil) {
        guard let w = window ?? NSApp.keyWindow ?? NSApp.mainWindow, let content = w.contentView else { return }
        let v = ToastView(text: text, kind: kind)
        content.addSubview(v)
        let size = v.fittingSize
        let width = min(content.bounds.width - 40, max(200, size.width))
        v.frame = NSRect(x: (content.bounds.width - width) / 2, y: 28, width: width, height: size.height)
        v.autoresizingMask = [.minXMargin, .maxXMargin, .maxYMargin]
        Task { @MainActor in
            try? await Task.sleep(nanoseconds: kind == "error" ? 5_000_000_000 : 2_600_000_000)
            v.removeFromSuperview()
        }
    }
    public static func error(_ e: Error, in window: NSWindow? = nil) { show(errorText(e), kind: "error", in: window) }
    public static func success(_ s: String, in window: NSWindow? = nil) { show(s, kind: "success", in: window) }
}

final class ToastView: ColorView {
    init(text: String, kind: String) {
        super.init(frame: .zero)
        color = NSColor.windowBackgroundColor.blended(withFraction: 0.04, of: .labelColor)
        borderColor = kind == "error" ? Palette.color("danger") : (kind == "success" ? Palette.color("success") : NSColor.separatorColor)
        cornerRadius = 7
        let icon = NSImageView(image: Icons.image(kind == "error" ? "error" : (kind == "success" ? "success" : "info"), size: 15,
                                                  color: kind == "error" ? Palette.color("danger") : (kind == "success" ? Palette.color("success") : .secondaryLabelColor)))
        let l = NSTextField.wrapping(text, font: Theme.font, width: 520)
        let s = hstack([icon, l], spacing: 8)
        pin(s, insets: NSEdgeInsets(top: 8, left: 12, bottom: 8, right: 14))
    }
    required init?(coder: NSCoder) { fatalError() }
}

/// 就地显示的提示条（表单底部的错误、成功信息）。
public final class MessageBar: NSView {
    private let icon = NSImageView()
    private let label = NSTextField.wrapping("", font: Theme.smallFont, width: 460)
    public init() {
        super.init(frame: .zero)
        let s = hstack([icon, label], spacing: 6, align: .top)
        pin(s)
        isHidden = true
    }
    public required init?(coder: NSCoder) { fatalError() }
    public func show(_ text: String, kind: String = "error") {
        let c = kind == "error" ? Palette.color("danger") : (kind == "success" ? Palette.color("success") : NSColor.secondaryLabelColor)
        icon.image = Icons.image(kind == "error" ? "error" : (kind == "success" ? "check" : "info"), size: 14, color: c)
        label.stringValue = text
        label.textColor = kind == "error" ? c : .labelColor
        isHidden = text.isEmpty
    }
    public func clear() { show("") }
}

public enum Dialogs {
    /// 确认框（以窗口表单显示）；danger 时确定按钮是破坏性样式。
    public static func confirm(_ title: String, message: String = "", ok: String? = nil, danger: Bool = false, in window: NSWindow? = nil) async -> Bool {
        let a = NSAlert()
        a.messageText = title
        a.informativeText = message
        a.alertStyle = danger ? .critical : .warning
        let okBtn = a.addButton(withTitle: ok ?? tr("common.ok"))
        if danger, #available(macOS 11.0, *) { okBtn.hasDestructiveAction = true }
        a.addButton(withTitle: tr("common.cancel"))
        return await run(a, in: window) == .alertFirstButtonReturn
    }

    /// 三个按钮的选择（返回 0/1/2）。
    public static func choose(_ title: String, message: String, buttons: [String], checkbox: String? = nil, in window: NSWindow? = nil) async -> (Int, Bool) {
        let a = NSAlert()
        a.messageText = title
        a.informativeText = message
        for b in buttons { a.addButton(withTitle: b) }
        if let cb = checkbox { a.showsSuppressionButton = true; a.suppressionButton?.title = cb }
        let r = await run(a, in: window)
        return (r.rawValue - NSApplication.ModalResponse.alertFirstButtonReturn.rawValue, a.suppressionButton?.state == .on)
    }

    public static func info(_ title: String, message: String = "", in window: NSWindow? = nil) async {
        let a = NSAlert()
        a.messageText = title
        a.informativeText = message
        a.addButton(withTitle: tr("common.ok"))
        _ = await run(a, in: window)
    }

    /// 输入一行文字。expected 不为空时必须输入完全一致才能确定（危险操作输入对象名确认）。
    public static func prompt(_ title: String, message: String = "", value: String = "", placeholder: String = "", ok: String? = nil,
                              expected: String? = nil, danger: Bool = false, in window: NSWindow? = nil) async -> String? {
        let a = NSAlert()
        a.messageText = title
        a.informativeText = message
        a.alertStyle = danger ? .critical : .informational
        let okBtn = a.addButton(withTitle: ok ?? tr("common.ok"))
        if danger, #available(macOS 11.0, *) { okBtn.hasDestructiveAction = true }
        a.addButton(withTitle: tr("common.cancel"))
        let f = NSTextField.input(value, placeholder: placeholder)
        f.frame = NSRect(x: 0, y: 0, width: 300, height: 24)
        a.accessoryView = f
        a.window.initialFirstResponder = f
        if let expected {
            okBtn.isEnabled = value == expected
            let watcher = FieldWatcher(field: f) { okBtn.isEnabled = $0 == expected }
            objc_setAssociatedObject(a, &FieldWatcher.key, watcher, .OBJC_ASSOCIATION_RETAIN)
        }
        let r = await run(a, in: window)
        return r == .alertFirstButtonReturn ? f.stringValue : nil
    }

    public static func run(_ a: NSAlert, in window: NSWindow?) async -> NSApplication.ModalResponse {
        if let w = window ?? NSApp.keyWindow ?? NSApp.mainWindow, w.isVisible, w.attachedSheet == nil {
            return await withCheckedContinuation { c in
                a.beginSheetModal(for: w) { r in c.resume(returning: r) }
            }
        }
        return a.runModal()
    }
}

/// 监听输入框内容变化（危险操作的「输入名称确认」用）。
final class FieldWatcher: NSObject, NSTextFieldDelegate {
    nonisolated(unsafe) static var key = 0
    let fn: (String) -> Void
    init(field: NSTextField, fn: @escaping (String) -> Void) {
        self.fn = fn
        super.init()
        field.delegate = self
    }
    func controlTextDidChange(_ obj: Notification) {
        if let f = obj.object as? NSTextField { fn(f.stringValue) }
    }
}

// MARK: - 剪贴板

public enum Clipboard {
    public static func copy(_ s: String) {
        let pb = NSPasteboard.general
        pb.clearContents()
        pb.setString(s, forType: .string)
    }
    public static var string: String? { NSPasteboard.general.string(forType: .string) }
}

// MARK: - 分隔线

public func hline() -> NSView {
    let v = ColorView(color: .separatorColor)
    v.translatesAutoresizingMaskIntoConstraints = false
    v.heightAnchor.constraint(equalToConstant: 1).isActive = true
    return v
}

public func vline() -> NSView {
    let v = ColorView(color: .separatorColor)
    v.translatesAutoresizingMaskIntoConstraints = false
    v.widthAnchor.constraint(equalToConstant: 1).isActive = true
    return v
}

/// 工具栏：一行左对齐的控件，底部一条分隔线。
public final class ToolbarView: ColorView {
    public let stack = NSStackView()
    public init(height: CGFloat = 32) {
        super.init(frame: .zero)
        color = .clear
        borderColor = .separatorColor
        borderEdges = .maxY
        stack.orientation = .horizontal
        stack.spacing = 2
        stack.alignment = .centerY
        stack.distribution = .fill
        stack.edgeInsets = NSEdgeInsets(top: 0, left: 6, bottom: 0, right: 6)
        pin(stack)
        translatesAutoresizingMaskIntoConstraints = false
        heightAnchor.constraint(equalToConstant: Theme.s(height)).isActive = true
    }
    public required init?(coder: NSCoder) { fatalError() }
    public func add(_ views: NSView...) { views.forEach { stack.addArrangedSubview($0) } }
    public func separator() {
        let v = vline()
        v.heightAnchor.constraint(equalToConstant: Theme.s(16)).isActive = true
        let wrap = NSView()
        wrap.translatesAutoresizingMaskIntoConstraints = false
        wrap.widthAnchor.constraint(equalToConstant: 9).isActive = true
        wrap.addSubview(v)
        v.centerXAnchor.constraint(equalTo: wrap.centerXAnchor).isActive = true
        v.centerYAnchor.constraint(equalTo: wrap.centerYAnchor).isActive = true
        wrap.heightAnchor.constraint(equalToConstant: Theme.s(16)).isActive = true
        stack.addArrangedSubview(wrap)
    }
    public func flexible() { stack.addArrangedSubview(spacer()) }
}

/// 加载中的小转圈。
public func spinner(small: Bool = true) -> NSProgressIndicator {
    let p = NSProgressIndicator()
    p.style = .spinning
    p.controlSize = small ? .small : .regular
    p.isDisplayedWhenStopped = false
    return p
}

/// 包一层带内边距的视图。
public func padded(_ v: NSView, _ insets: NSEdgeInsets) -> NSView {
    let box = NSView()
    box.pin(v, insets: insets)
    return box
}

extension NSSavePanel {
    /// 按扩展名限制可选的文件（打开与保存面板通用；allowedFileTypes 从 macOS 12 起弃用）。
    func allow(extensions: [String]) {
        allowedContentTypes = extensions.compactMap { UTType(filenameExtension: $0) }
    }
}

extension String {
    /// 空串变成 nil（toolTip 之类「没有就不显示」的属性用）。
    var nilIfEmpty: String? { isEmpty ? nil : self }
}
