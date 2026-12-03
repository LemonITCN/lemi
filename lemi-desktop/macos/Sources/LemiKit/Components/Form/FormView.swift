import AppKit

/// 通用表单渲染器：驱动 Info.form、存储目标 kinds、通知渠道 kinds 的字段描述都用它（spec §6.1 FormField）。
/// 字段类型 text / password / number / select / bool / textarea / list / file，show_if 条件显示，分组，「i」说明气泡。
/// 左列标签右对齐、右列控件（Mac 偏好设置的标准排法）。
/// 密钥字段只写不读：已设置时占位提示「留空则保持不变」；设了 clearText 时，可选密钥旁有「清除」，清除的键进 cleared（随请求的 clear 列表提交）。
public final class FormView: NSView, NSTextFieldDelegate, NSTextViewDelegate {
    public let fields: [FormField]
    public private(set) var values: JSON
    public var secretsSet: Set<String>
    public var onChange: ((String) -> Void)?
    /// 自定义控件（例如 SQLite 文件选择）：返回 nil 用默认控件
    public var customControl: ((FormField) -> NSView?)?
    public var labelWidth: CGFloat = 150
    /// 已设置的密钥字段的占位提示
    public var keptText = tr("conn.secretKept")
    /// 非空时可选密钥字段旁显示这个文字的「清除」按钮
    public var clearText: String?
    /// 用户清除了的已设置密钥（提交时放进 clear 列表）
    public private(set) var cleared: [String] = []

    private let grid = NSGridView()
    private var controls: [String: NSView] = [:]
    private var rows: [String: NSGridRow] = [:]
    private var built = false

    public init(fields: [FormField], values: JSON = [:], secretsSet: Set<String> = []) {
        self.fields = fields
        self.secretsSet = secretsSet
        var v = values.isObject ? values : [:]
        for f in fields where v[f.key].isNull && !f.defaultValue.isNull { v[f.key] = f.defaultValue }
        self.values = v
        super.init(frame: .zero)
        grid.rowSpacing = Theme.s(8)
        grid.columnSpacing = Theme.s(10)
        grid.yPlacement = .center
        pin(grid)
    }
    public required init?(coder: NSCoder) { fatalError() }

    public override func viewWillMove(toSuperview newSuperview: NSView?) {
        super.viewWillMove(toSuperview: newSuperview)
        if !built { build() }
    }

    /// 立即构建（需要在加入视图层次前取控件时）。
    public func build() {
        guard !built else { return }
        built = true
        for f in fields {
            let ctl = makeControl(f)
            controls[f.key] = ctl
            let label: NSView
            if f.type == "bool" {
                label = NSView()
            } else {
                let l = NSTextField.label(f.label + "：", font: Theme.font, color: .labelColor)
                l.alignment = .right
                label = l
            }
            var tail: [NSView] = []
            if !f.help.isEmpty { tail.append(InfoButton(f.help)) }
            if let ct = clearText, f.secret, !f.required, secretsSet.contains(f.key) {
                let b = Button(title: ct) { [weak self] in self?.clearSecret(f) }
                b.controlSize = .small
                b.bezelStyle = .inline
                b.identifier = .init("clear:" + f.key)
                tail.append(b)
            }
            let right: NSView = tail.isEmpty ? ctl : hstack([ctl] + tail, spacing: 4)
            let row = grid.addRow(with: [label, right])
            if ["textarea", "list", "privileges"].contains(f.type) { row.yPlacement = .top }
            rows[f.key] = row
        }
        if grid.numberOfColumns > 0 {
            grid.column(at: 0).width = labelWidth
            grid.column(at: 0).xPlacement = .trailing
            grid.column(at: 1).xPlacement = .fill
        }
        refreshVisibility()
    }

    private func makeControl(_ f: FormField) -> NSView {
        if let c = customControl?(f) { return c }
        let v = values[f.key]
        switch f.type {
        case "bool":
            let b = NSButton(checkboxWithTitle: f.label, target: self, action: #selector(changed(_:)))
            b.font = Theme.font
            b.state = v.boolValue ? .on : .off
            b.identifier = .init(f.key)
            return b
        case "select":
            let p = NSPopUpButton()
            p.font = Theme.font
            for o in f.options { p.addItem(withTitle: o.label); p.lastItem?.representedObject = o.value }
            if let i = f.options.firstIndex(where: { $0.value == v.str }) { p.selectItem(at: i) } else if !f.options.isEmpty && v.isNull {
                p.selectItem(at: 0)
                values[f.key] = JSON(f.options[0].value)
            }
            p.target = self
            p.action = #selector(changed(_:))
            p.identifier = .init(f.key)
            return p
        case "textarea", "list":
            let tv = NSTextView()
            tv.isRichText = false
            tv.font = f.type == "list" ? Theme.font : Theme.mono(11.5)
            tv.string = f.type == "list" ? (v.isArray ? v.arrayValue.map { $0.str }.joined(separator: "\n") : v.str) : v.str
            tv.isAutomaticQuoteSubstitutionEnabled = false
            tv.isAutomaticSpellingCorrectionEnabled = false
            tv.textContainerInset = NSSize(width: 4, height: 4)
            tv.identifier = .init(f.key)
            tv.delegate = self
            tv.isVerticallyResizable = true
            tv.autoresizingMask = [.width]
            let s = NSScrollView()
            s.documentView = tv
            s.hasVerticalScroller = true
            s.borderType = .bezelBorder
            s.translatesAutoresizingMaskIntoConstraints = false
            s.heightAnchor.constraint(equalToConstant: Theme.s(76)).isActive = true
            if f.secret && secretsSet.contains(f.key) { tv.setAccessibilityPlaceholderValue(keptText) }
            return s
        case "file":
            let tf = NSTextField.input(v.str, placeholder: f.placeholder)
            tf.identifier = .init(f.key)
            tf.delegate = self
            let btn = Button(title: tr("mac.form.chooseFile")) { [weak self, weak tf] in
                guard let self, let tf else { return }
                let p = NSOpenPanel()
                p.canChooseDirectories = false
                p.allowsMultipleSelection = false
                if p.runModal() == .OK, let url = p.url {
                    // 证书、私钥类字段：读成文本放进表单（与网页版粘贴 PEM 一致）
                    if let text = try? String(contentsOf: url, encoding: .utf8), text.utf8.count < 1 << 20 {
                        tf.stringValue = text
                    } else {
                        tf.stringValue = url.path
                    }
                    self.values[f.key] = JSON(tf.stringValue)
                    self.onChange?(f.key)
                }
            }
            return hstack([tf, btn], spacing: 6)
        default:
            let secure = f.type == "password" || f.secret
            let tf = NSTextField.input(v.isNull ? "" : v.str, placeholder: f.secret && secretsSet.contains(f.key) ? keptText : f.placeholder, secure: secure)
            tf.identifier = .init(f.key)
            tf.delegate = self
            if f.type == "number" { tf.alignment = .left }
            tf.widthAnchor.constraint(greaterThanOrEqualToConstant: Theme.s(240)).isActive = true
            return tf
        }
    }

    @objc private func changed(_ sender: NSControl) {
        guard let key = sender.identifier?.rawValue else { return }
        if let b = sender as? NSButton { values[key] = JSON(b.state == .on) }
        if let p = sender as? NSPopUpButton { values[key] = JSON((p.selectedItem?.representedObject as? String) ?? p.titleOfSelectedItem ?? "") }
        refreshVisibility()
        onChange?(key)
    }

    public func controlTextDidChange(_ obj: Notification) {
        guard let tf = obj.object as? NSTextField, let key = tf.identifier?.rawValue else { return }
        values[key] = JSON(tf.stringValue)
        if !tf.stringValue.isEmpty { cleared.removeAll { $0 == key } }
        refreshVisibility()
        onChange?(key)
    }

    public func textDidChange(_ notification: Notification) {
        guard let tv = notification.object as? NSTextView, let key = tv.identifier?.rawValue else { return }
        if fields.first(where: { $0.key == key })?.type == "list" {
            // 一行一项（也认逗号、分号），去空白、去空项
            let items = tv.string.components(separatedBy: CharacterSet(charactersIn: "\n,，;；")).map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }
            values[key] = JSON(items.map { JSON($0) })
        } else {
            values[key] = JSON(tv.string)
        }
        if !tv.string.isEmpty { cleared.removeAll { $0 == key } }
        onChange?(key)
    }

    /// 清除一个已设置的密钥：清空输入、占位改回字段自己的，键记进 cleared
    private func clearSecret(_ f: FormField) {
        values[f.key] = .null
        if !cleared.contains(f.key) { cleared.append(f.key) }
        if let tf = controls[f.key] as? NSTextField { tf.stringValue = ""; tf.placeholderString = f.placeholder }
        if let s = controls[f.key] as? NSScrollView, let tv = s.documentView as? NSTextView { tv.string = ""; tv.setAccessibilityPlaceholderValue(f.placeholder) }
        if let row = rows[f.key], row.numberOfCells > 1 {
            for v in (row.cell(at: 1).contentView?.subviews ?? []) where v.identifier?.rawValue == "clear:" + f.key { v.isHidden = true }
        }
        onChange?(f.key)
    }

    private func visible(_ f: FormField) -> Bool {
        for (k, vals) in f.showIf where !vals.contains(values[k].str) {
            // 布尔值：show_if 里写 "true"/"false"
            if case .bool(let b) = values[k], vals.contains(b ? "true" : "false") { continue }
            return false
        }
        return true
    }

    private func refreshVisibility() {
        for f in fields { rows[f.key]?.isHidden = !visible(f) }
    }

    public func value(_ key: String) -> JSON { values[key] }

    /// 表单字段以外、要随表单一起提交的参数（例如本机 SQLite 文件的 file_mode / path）；值为 null 时不提交。
    private var extras = Set<String>()
    public func setExtra(_ key: String, _ v: JSON) {
        values[key] = v
        extras.insert(key)
    }

    public func setValue(_ key: String, _ v: JSON) {
        values[key] = v
        if let tf = controls[key] as? NSTextField { tf.stringValue = v.str }
        if let b = controls[key] as? NSButton, b.allowsMixedState == false { b.state = v.boolValue ? .on : .off }
        if let p = controls[key] as? NSPopUpButton, let i = p.itemArray.firstIndex(where: { ($0.representedObject as? String) == v.str }) { p.selectItem(at: i) }
        refreshVisibility()
    }

    /// 提交用的值：数字字段转成数字；隐藏字段与没填的密钥字段不提交（密钥只写不读，留空表示保持原值）。
    public func payload() -> JSON {
        var out = JSONObject()
        for f in fields {
            var v = values[f.key]
            if f.secret && v.str.isEmpty { continue }
            if f.type == "number" {
                if v.str.isEmpty { continue }
                if let d = Double(v.str) { v = .number(d) }
            }
            if !visible(f) && !(f.secret) { if v.isNull { continue } }
            if !v.isNull { out[f.key] = v }
        }
        for k in extras where !values[k].isNull { out[k] = values[k] }
        return .object(out)
    }

    /// 必填项检查：返回第一个没填的字段名。
    public func missingRequired() -> String? {
        for f in fields where f.required && visible(f) {
            if f.secret && secretsSet.contains(f.key) && !cleared.contains(f.key) { continue }
            let v = values[f.key]
            if f.type == "list" { if v.arrayValue.isEmpty && v.str.isEmpty { return f.label } else { continue } }
            if v.str.trimmingCharacters(in: .whitespaces).isEmpty && f.type != "bool" { return f.label }
        }
        return nil
    }
}
