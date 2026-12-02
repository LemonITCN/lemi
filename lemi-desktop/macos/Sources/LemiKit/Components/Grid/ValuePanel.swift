import AppKit

/// 值面板（spec §9.1）：查看与编辑单个单元格的完整值——文本 / JSON（格式化与校验）/ 十六进制 / 图片预览 / 日期选择；可加载完整值。
final class ValuePanel: NSViewController {
    private let column: ResultColumn
    private var value: JSON
    private let editable: Bool
    private let loadFull: (() async throws -> JSON)?
    private let onSave: (JSON) -> Void

    private var mode = "text"
    private let modes = NSSegmentedControl()
    private var modeKeys: [String] = []
    private let nullBox = NSButton(checkboxWithTitle: "NULL", target: nil, action: nil)
    private let textView = NSTextView()
    private let textScroll = NSScrollView()
    private let imageView = NSImageView()
    private let datePicker = NSDatePicker()
    private let message = MessageBar()
    private let loadBtn = Button(title: tr("mac.value.loadFull"))
    private let body = NSView()

    static func present(on window: NSWindow, column: ResultColumn, value: JSON, editable: Bool,
                        loadFull: (() async throws -> JSON)?, onSave: @escaping (JSON) -> Void) {
        let vc = ValuePanel(column: column, value: value, editable: editable, loadFull: loadFull, onSave: onSave)
        let w = NSWindow(contentViewController: vc)
        w.styleMask = [.titled, .resizable]
        w.title = column.name
        w.setContentSize(NSSize(width: 640, height: 460))
        window.beginSheet(w)
    }

    init(column: ResultColumn, value: JSON, editable: Bool, loadFull: (() async throws -> JSON)?, onSave: @escaping (JSON) -> Void) {
        self.column = column
        self.value = value
        self.editable = editable
        self.loadFull = loadFull
        self.onSave = onSave
        super.init(nibName: nil, bundle: nil)
    }
    required init?(coder: NSCoder) { fatalError() }

    private var bytes: Data? {
        if case .object(let o) = value, let b = o["$bin"] { return Data(base64Encoded: b.str) }
        return nil
    }
    private var isBinary: Bool { bytes != nil || column.kind == "binary" }
    private var isTruncated: Bool {
        if case .object(let o) = value {
            if o["$trunc"] != nil { return true }
            if let b = o["$bin"], let len = o["len"]?.int { return (Data(base64Encoded: b.str)?.count ?? 0) < len }
        }
        return false
    }
    private var isDateKind: Bool { ["date", "datetime", "timestamp", "time"].contains(column.kind) || (value["$ext"].str == "Date") }

    override func loadView() {
        let root = NSView(frame: NSRect(x: 0, y: 0, width: 640, height: 460))
        // 顶部：名称、类型、模式切换、NULL
        let title = NSTextField.label(column.name, font: Theme.boldFont)
        let type = NSTextField.secondary(column.type.lowercased())
        modeKeys = isBinary ? ["hex", "image"] : (isDateKind ? ["text", "date"] : ["text", "json"])
        modes.segmentCount = modeKeys.count
        for (i, k) in modeKeys.enumerated() {
            modes.setLabel(k == "text" ? tr("grid.text") : (k == "json" ? "JSON" : (k == "hex" ? "HEX" : (k == "image" ? tr("mac.value.image") : tr("mac.value.date")))), forSegment: i)
        }
        modes.target = self
        modes.action = #selector(modeChanged)
        nullBox.target = self
        nullBox.action = #selector(nullChanged)
        nullBox.isEnabled = editable
        let copyBtn = IconButton(icon: "copy", tooltip: tr("common.copy")) { [weak self] in
            guard let self else { return }
            Clipboard.copy(self.textView.string)
            Toast.show(tr("common.copied"), in: self.view.window)
        }
        let formatBtn = IconButton(icon: "format", tooltip: tr("mac.value.format")) { [weak self] in self?.prettyJSON() }
        let top = hstack([title, type, spacer(), loadBtn, modes, nullBox, formatBtn, copyBtn], spacing: 8)
        loadBtn.handler = { [weak self] in self?.loadAll() }
        loadBtn.isHidden = !(isTruncated && loadFull != nil)

        textView.isRichText = false
        textView.font = Theme.mono(12)
        textView.isAutomaticQuoteSubstitutionEnabled = false
        textView.isAutomaticDashSubstitutionEnabled = false
        textView.isAutomaticTextReplacementEnabled = false
        textView.isAutomaticSpellingCorrectionEnabled = false
        textView.isEditable = editable
        textView.allowsUndo = true
        textView.textContainerInset = NSSize(width: 6, height: 6)
        textView.isVerticallyResizable = true
        textView.autoresizingMask = [.width]
        textView.textContainer?.widthTracksTextView = true
        textScroll.documentView = textView
        textScroll.hasVerticalScroller = true
        textScroll.borderType = .bezelBorder
        imageView.imageScaling = .scaleProportionallyDown
        datePicker.datePickerStyle = .clockAndCalendar
        datePicker.datePickerElements = column.kind == "date" ? [.yearMonthDay] : (column.kind == "time" ? [.hourMinuteSecond] : [.yearMonthDay, .hourMinuteSecond])
        datePicker.isEnabled = editable

        let cancel = Button(title: tr(editable ? "common.cancel" : "common.close")) { [weak self] in self?.close() }
        cancel.keyEquivalent = "\u{1b}"
        let save = Button(title: tr("common.save"), primary: true) { [weak self] in self?.save() }
        save.isHidden = !editable
        let bottom = hstack([message, spacer(), cancel, save], spacing: 8)

        let stack = vstack([top, body, bottom], spacing: 10, align: .leading)
        stack.edgeInsets = NSEdgeInsets(top: 14, left: 16, bottom: 14, right: 16)
        for v in [top, body, bottom] { v.translatesAutoresizingMaskIntoConstraints = false; v.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -32).isActive = true }
        body.setContentHuggingPriority(.init(1), for: .vertical)
        body.heightAnchor.constraint(greaterThanOrEqualToConstant: 260).isActive = true
        root.pin(stack)
        view = root
        mode = modeKeys.first ?? "text"
        if column.kind == "json" || value["$json"].isObject || value["$json"].isArray { if modeKeys.contains("json") { mode = "json" } }
        fill()
        if isTruncated && loadFull != nil { loadAll() }
    }

    private func showBody() {
        body.removeAllSubviews()
        let v: NSView
        switch mode {
        case "image": v = imageView
        case "date": v = datePicker
        default: v = textScroll
        }
        body.pin(v)
        modes.selectedSegment = modeKeys.firstIndex(of: mode) ?? 0
    }

    private func fill() {
        nullBox.state = value.isNull ? .on : .off
        if let b = bytes {
            textView.string = b.map { String(format: "%02X", $0) }.joined(separator: " ")
            imageView.image = NSImage(data: b)
            if imageView.image != nil, mode == "hex", modeKeys.contains("image") { mode = "image" }
        } else if value == GridModel.defaultValue {
            textView.string = ""
        } else {
            textView.string = CellText.plain(value)
            if mode == "json" { prettyJSON() }
            if isDateKind, let d = parseDate(textView.string) { datePicker.dateValue = d }
        }
        showBody()
        updateEnabled()
    }

    private func updateEnabled() {
        let isNull = nullBox.state == .on
        textView.isEditable = editable && !isNull
        textView.textColor = isNull ? .tertiaryLabelColor : .labelColor
    }

    @objc private func modeChanged() {
        let k = modeKeys[max(0, modes.selectedSegment)]
        if k == "json" { prettyJSON() }
        if mode == "date", k == "text" { textView.string = formatDate(datePicker.dateValue) }
        if k == "date", let d = parseDate(textView.string) { datePicker.dateValue = d }
        mode = k
        showBody()
    }

    @objc private func nullChanged() { updateEnabled() }

    private func prettyJSON() {
        guard let j = try? JSON.parse(textView.string) else {
            if mode == "json" && !textView.string.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { message.show(tr("mac.value.jsonInvalid")) }
            return
        }
        message.clear()
        textView.string = j.pretty()
    }

    private func loadAll() {
        guard let f = loadFull else { return }
        message.show(tr("grid.truncated"), kind: "info")
        Task { @MainActor [weak self] in
            do {
                let v = try await f()
                self?.value = v
                self?.message.clear()
                self?.loadBtn.isHidden = true
                self?.fill()
            } catch { self?.message.show(errorText(error)) }
        }
    }

    private func dateFormat() -> String {
        switch column.kind {
        case "date": return "yyyy-MM-dd"
        case "time": return "HH:mm:ss"
        default: return "yyyy-MM-dd HH:mm:ss"
        }
    }
    private func formatDate(_ d: Date) -> String {
        let f = DateFormatter(); f.locale = Locale(identifier: "en_US_POSIX"); f.dateFormat = dateFormat(); return f.string(from: d)
    }
    private func parseDate(_ s: String) -> Date? {
        let f = DateFormatter(); f.locale = Locale(identifier: "en_US_POSIX")
        for fmt in [dateFormat(), "yyyy-MM-dd HH:mm:ss", "yyyy-MM-dd'T'HH:mm:ss", "yyyy-MM-dd", "HH:mm:ss"] {
            f.dateFormat = fmt
            if let d = f.date(from: String(s.prefix(19))) { return d }
        }
        return nil
    }

    private func save() {
        if nullBox.state == .on { onSave(.null); close(); return }
        let text = mode == "date" ? formatDate(datePicker.dateValue) : textView.string
        if isBinary {
            let hex = text.replacingOccurrences(of: " ", with: "").replacingOccurrences(of: "\n", with: "").replacingOccurrences(of: "0x", with: "")
            guard hex.count % 2 == 0, hex.allSatisfy({ $0.isHexDigit }) else { message.show(tr("grid.badHex")); return }
            var d = Data()
            var i = hex.startIndex
            while i < hex.endIndex {
                let j = hex.index(i, offsetBy: 2)
                d.append(UInt8(hex[i..<j], radix: 16) ?? 0)
                i = j
            }
            onSave(["$bin": JSON(d.base64EncodedString()), "len": JSON(d.count)])
            close()
            return
        }
        if case .object(let o) = value, let t = o["$ext"] {
            onSave(["$ext": t, "v": JSON(text)])
            close()
            return
        }
        if mode == "json" || column.kind == "json" || value["$json"].isObject || value["$json"].isArray {
            let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty {
                guard let j = try? JSON.parse(trimmed) else { message.show(tr("mac.value.jsonInvalid")); return }
                if !value["$json"].isNull { onSave(["$json": j]) } else { onSave(.string(j.encoded())) }
                close()
                return
            }
        }
        onSave(.string(text))
        close()
    }

    private func close() {
        guard let w = view.window else { return }
        w.sheetParent?.endSheet(w)
    }
}
