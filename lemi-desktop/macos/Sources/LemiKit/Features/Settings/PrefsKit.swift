import AppKit

/// 偏好设置页的公共件：说明文字、卡片式清单、多行输入、满宽排放（实例管理、空间、账号各页共用）。
extension PrefsPage {
    /// 页的内容宽度（左右各留 28）
    var contentInset: CGFloat { 56 }

    /// 说明：做成最近一个小节标题后面的 i 气泡（界面不铺解释性小字）；页开头还没有小节标题时用页名作标题
    func desc(_ s: String) {
        if lastHeader == nil { section(pageTitle) }
        lastHeader?.addArrangedSubview(InfoButton(s))
    }

    /// 占满页宽
    func addFull(_ v: NSView) {
        add(v)
        v.translatesAutoresizingMaskIntoConstraints = false
        v.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -contentInset).isActive = true
    }

    /// 卡片式清单：圆角细边框里一行一项、行间细线；没有内容时显示 empty
    func card(_ rows: [NSView], empty: String? = nil) -> NSView {
        let c = ColorView(color: NSColor.labelColor.withAlphaComponent(0.025))
        c.cornerRadius = 8
        c.borderColor = .separatorColor
        var items: [NSView] = []
        if rows.isEmpty, let empty {
            items.append(NSTextField.label(empty, font: Theme.font, color: .secondaryLabelColor))
        }
        for (i, r) in rows.enumerated() {
            if i > 0 { items.append(hline()) }
            items.append(r)
        }
        let v = vstack(items, spacing: 8)
        c.pin(v, insets: NSEdgeInsets(top: 10, left: 14, bottom: 10, right: 14))
        for x in items { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        return c
    }

    /// 清单的一行：图标（可空）+ 主文字与副文字 + 右侧控件
    func listRow(icon: String? = nil, iconColor: NSColor? = nil, title: String, titleColor: NSColor = .labelColor, sub: String = "", badges: [NSView] = [], trailing: [NSView] = []) -> NSView {
        var left: [NSView] = []
        if let icon {
            let iv = NSImageView(image: Icons.image(icon, size: Theme.s(16), color: iconColor ?? .secondaryLabelColor))
            left.append(iv)
        }
        let t = NSTextField.label(title, font: Theme.font, color: titleColor)
        t.lineBreakMode = .byTruncatingTail
        var lines: [NSView] = [hstack([t] + badges, spacing: 6)]
        if !sub.isEmpty {
            let s = NSTextField.label(sub, font: Theme.smallFont, color: .secondaryLabelColor)
            s.lineBreakMode = .byTruncatingTail
            s.toolTip = sub
            lines.append(s)
        }
        let main = vstack(lines, spacing: 2)
        main.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        return hstack(left + [main, spacer()] + trailing, spacing: 10)
    }

    /// 多行输入（文本框带滚动条）；fn 在每次改动时调用
    func textArea(_ value: String, height: CGFloat = 110, mono: Bool = false, placeholder: String = "", editable: Bool = true, _ fn: @escaping (String) -> Void) -> NSScrollView {
        let tv = NSTextView()
        tv.isRichText = false
        tv.font = mono ? Theme.mono(12) : Theme.font
        tv.string = value
        tv.isEditable = editable
        tv.isAutomaticQuoteSubstitutionEnabled = false
        tv.isAutomaticDashSubstitutionEnabled = false
        tv.isAutomaticSpellingCorrectionEnabled = false
        tv.textContainerInset = NSSize(width: 4, height: 5)
        tv.isVerticallyResizable = true
        tv.autoresizingMask = [.width]
        tv.setAccessibilityPlaceholderValue(placeholder)
        let w = TextViewWatcher(fn)
        tv.delegate = w
        objc_setAssociatedObject(tv, &FieldWatcher.key, w, .OBJC_ASSOCIATION_RETAIN)
        let s = NSScrollView()
        s.documentView = tv
        s.hasVerticalScroller = true
        s.borderType = .bezelBorder
        s.translatesAutoresizingMaskIntoConstraints = false
        s.heightAnchor.constraint(equalToConstant: height).isActive = true
        return s
    }

    /// 数字输入（文字框，取值时转整数）
    func numberField(_ v: JSON, width: CGFloat = 90, _ fn: @escaping (Int) -> Void) -> NSTextField {
        let f = field(v.isNull ? "" : v.str, width: width) { fn(Int($0.trimmingCharacters(in: .whitespaces)) ?? 0) }
        f.alignment = .right
        return f
    }

    /// 只显示一次的密钥（临时口令、邀请链接、访问令牌）：说明 + 可选中的等宽文字 + 复制
    func showSecret(title: String, note: String, value: String) {
        let a = NSAlert()
        a.messageText = title
        a.informativeText = note
        let f = NSTextField.label(value, font: Theme.mono(12))
        f.isSelectable = true
        f.lineBreakMode = .byCharWrapping
        f.maximumNumberOfLines = 4
        f.preferredMaxLayoutWidth = 360
        f.frame = NSRect(x: 0, y: 0, width: 360, height: 48)
        a.accessoryView = f
        a.addButton(withTitle: tr("common.copy"))
        a.addButton(withTitle: tr("common.close"))
        let done: (NSApplication.ModalResponse) -> Void = { r in if r == .alertFirstButtonReturn { Clipboard.copy(value) } }
        if let w = view.window, NSApp.activationPolicy() != .prohibited {
            a.beginSheetModal(for: w) { r in MainActor.assumeIsolated { done(r) } }
        }
    }
}

/// NSTextView 的改动回调
final class TextViewWatcher: NSObject, NSTextViewDelegate {
    let fn: (String) -> Void
    init(_ fn: @escaping (String) -> Void) { self.fn = fn }
    func textDidChange(_ notification: Notification) {
        if let tv = notification.object as? NSTextView { fn(tv.string) }
    }
}
