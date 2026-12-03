import AppKit

/// 执行时间（与服务端 sched.Spec 同构，网页版 agent-tasks/schedule.ts + ScheduleFields.vue）：
/// 每天 / 每周 / 每月 / 每小时 / Cron / 仅手动，另有时区。备份计划、还原校验、定时任务共用。
enum Schedule {
    static let kinds = ["daily", "weekly", "monthly", "hourly", "cron", "manual"]

    static func defaultSpec(time: String = "09:00") -> JSON {
        ["kind": "daily", "time": JSON(time), "minute": 0, "weekdays": [1], "day": 1, "cron": "0 9 * * 1-5", "timezone": JSON(TimeZone.current.identifier)]
    }

    /// 只留当前类型需要的字段，免得服务端校验到无关字段。
    static func clean(_ s: JSON) -> JSON {
        let kind = s["kind"].string ?? "daily"
        var out: JSON = ["kind": JSON(kind)]
        if kind != "manual", !s["timezone"].str.isEmpty { out["timezone"] = s["timezone"] }
        switch kind {
        case "hourly": out["minute"] = JSON(s["minute"].int ?? 0)
        case "daily": out["time"] = JSON(s["time"].string ?? "09:00")
        case "weekly":
            out["time"] = JSON(s["time"].string ?? "09:00")
            out["weekdays"] = JSON(s["weekdays"].arrayValue.compactMap { $0.int }.sorted().map { JSON($0) })
        case "monthly":
            out["time"] = JSON(s["time"].string ?? "09:00")
            out["day"] = JSON(s["day"].int ?? 1)
        case "cron": out["cron"] = JSON(s["cron"].str.trimmingCharacters(in: .whitespaces))
        default: break
        }
        return out
    }

    static func describe(_ s: JSON) -> String {
        switch s["kind"].str {
        case "manual": return tr("tasks.desc.manual")
        case "hourly": return tr("tasks.desc.hourly", ["m": String(format: "%02d", s["minute"].intValue)])
        case "daily": return tr("tasks.desc.daily", ["t": s["time"].str])
        case "weekly":
            let d = s["weekdays"].arrayValue.compactMap { $0.int }.sorted().map { tr("tasks.wd.\($0)") }.joined(separator: L10n.lang == "en" ? ", " : "、")
            return tr("tasks.desc.weekly", ["d": d, "t": s["time"].str])
        case "monthly": return tr("tasks.desc.monthly", ["d": s["day"].str, "t": s["time"].str])
        case "cron": return tr("tasks.desc.cron", ["c": s["cron"].str])
        default: return ""
        }
    }
}

/// 执行时间的表单：类型分段、按类型显示的字段、时区，底部是文字说明。
/// kinds 限定可选类型（还原校验只有 不定时 / 每天 / 每周 / 每月），manualLabel 换掉「仅手动」的叫法。
final class ScheduleEditor: NSStackView {
    private(set) var spec: JSON
    var onChange: (() -> Void)?
    private let kindBar: SegmentBar
    private let fields = NSGridView()
    private let preview = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)

    init(spec: JSON, kinds: [String] = Schedule.kinds, manualLabel: String? = nil) {
        var s = Schedule.defaultSpec()
        for (k, v) in spec.object?.pairs ?? [] { s[k] = v }
        if !kinds.contains(s["kind"].str) { s["kind"] = JSON(kinds.first ?? "daily") }
        self.spec = s
        kindBar = SegmentBar(items: kinds.map { $0 == "manual" ? (manualLabel ?? tr("tasks.kind.manual")) : tr("tasks.kind." + $0) },
                             selected: kinds.firstIndex(of: s["kind"].str) ?? 0)
        super.init(frame: .zero)
        orientation = .vertical
        alignment = .leading
        spacing = 8
        kindBar.onChange = { [weak self] i in
            guard let self else { return }
            self.spec["kind"] = JSON(kinds[i])
            self.rebuild()
            self.onChange?()
        }
        fields.rowSpacing = 8
        fields.columnSpacing = 10
        fields.yPlacement = .center
        addArrangedSubview(kindBar)
        addArrangedSubview(fields)
        addArrangedSubview(preview)
        rebuild()
    }
    required init?(coder: NSCoder) { fatalError() }

    private func set(_ k: String, _ v: JSON) {
        spec[k] = v
        preview.stringValue = Schedule.describe(Schedule.clean(spec))
        onChange?()
    }

    private func rebuild() {
        while fields.numberOfRows > 0 { fields.removeRow(at: 0) }
        let kind = spec["kind"].str
        fields.isHidden = kind == "manual"
        preview.isHidden = kind == "manual"
        func label(_ s: String) -> NSTextField { NSTextField.label(s + "：", font: Theme.font) }
        if kind == "hourly" {
            let m = NSTextField.input(spec["minute"].str)
            m.widthAnchor.constraint(equalToConstant: 70).isActive = true
            let w = FieldWatcher(field: m) { [weak self] v in self?.set("minute", JSON(Int(v) ?? 0)) }
            objc_setAssociatedObject(m, &FieldWatcher.key, w, .OBJC_ASSOCIATION_RETAIN)
            fields.addRow(with: [label(tr("tasks.minute")), m])
        }
        if kind == "monthly" {
            let p = NSPopUpButton()
            for d in 1...31 { p.addItem(withTitle: tr("tasks.dayN", n: d)); p.lastItem?.tag = d }
            p.selectItem(withTag: spec["day"].int ?? 1)
            p.target = self
            p.action = #selector(dayChanged(_:))
            fields.addRow(with: [label(tr("tasks.day")), hstack([p, InfoButton(tr("tasks.dayHint"))], spacing: 4)])
        }
        if kind == "weekly" {
            let days = spec["weekdays"].arrayValue.compactMap { $0.int }
            let bar = NSStackView()
            bar.spacing = 4
            for d in [1, 2, 3, 4, 5, 6, 0] {
                let b = NSButton(checkboxWithTitle: tr("tasks.wd.\(d)"), target: self, action: #selector(dayToggled(_:)))
                b.tag = d
                b.state = days.contains(d) ? .on : .off
                bar.addArrangedSubview(b)
            }
            fields.addRow(with: [label(tr("tasks.weekdays")), bar])
        }
        if ["daily", "weekly", "monthly"].contains(kind) {
            let t = NSDatePicker()
            t.datePickerStyle = .textFieldAndStepper
            t.datePickerElements = [.hourMinute]
            let f = DateFormatter()
            f.dateFormat = "HH:mm"
            f.timeZone = TimeZone(identifier: "UTC")
            t.timeZone = TimeZone(identifier: "UTC")
            t.dateValue = f.date(from: spec["time"].string ?? "09:00") ?? Date(timeIntervalSince1970: 9 * 3600)
            t.target = self
            t.action = #selector(timeChanged(_:))
            fields.addRow(with: [label(tr("tasks.time")), t])
        }
        if kind == "cron" {
            let c = NSTextField.input(spec["cron"].str, placeholder: "0 3 * * *")
            c.font = Theme.mono(12)
            c.widthAnchor.constraint(equalToConstant: 200).isActive = true
            let w = FieldWatcher(field: c) { [weak self] v in self?.set("cron", JSON(v)) }
            objc_setAssociatedObject(c, &FieldWatcher.key, w, .OBJC_ASSOCIATION_RETAIN)
            fields.addRow(with: [label(tr("tasks.cron")), hstack([c, InfoButton(tr("tasks.cronHint"))], spacing: 4)])
        }
        if kind != "manual" {
            let z = NSPopUpButton()
            z.addItem(withTitle: tr("tasks.serverTz"))
            z.lastItem?.representedObject = ""
            for id in TimeZone.knownTimeZoneIdentifiers { z.addItem(withTitle: id); z.lastItem?.representedObject = id }
            if let i = z.itemArray.firstIndex(where: { ($0.representedObject as? String) == spec["timezone"].str }) { z.selectItem(at: i) }
            z.target = self
            z.action = #selector(tzChanged(_:))
            fields.addRow(with: [label(tr("tasks.timezone")), z])
        }
        if fields.numberOfRows > 0 { fields.column(at: 0).xPlacement = .trailing }
        preview.stringValue = Schedule.describe(Schedule.clean(spec))
    }

    @objc private func dayChanged(_ p: NSPopUpButton) { set("day", JSON(p.selectedTag())) }
    @objc private func dayToggled(_ b: NSButton) {
        var days = spec["weekdays"].arrayValue.compactMap { $0.int }
        if b.state == .on { if !days.contains(b.tag) { days.append(b.tag) } } else { days.removeAll { $0 == b.tag } }
        set("weekdays", JSON(days.sorted().map { JSON($0) }))
    }
    @objc private func timeChanged(_ t: NSDatePicker) {
        let f = DateFormatter()
        f.dateFormat = "HH:mm"
        f.timeZone = TimeZone(identifier: "UTC")
        set("time", JSON(f.string(from: t.dateValue)))
    }
    @objc private func tzChanged(_ p: NSPopUpButton) { set("timezone", JSON((p.selectedItem?.representedObject as? String) ?? "")) }
}
