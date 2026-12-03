import AppKit

/// ER 图（spec §10、docs/desktop.md §8.6）：勾选库里的表，核心 render.erd 排版，原生交互——拖动表（拖动中用
/// render.erd_edges 只重算连线）、缩放平移、适应窗口、导出 PNG（画到位图）/ SVG（render.erd_svg）。布局按服务器 + 连接 + 库存在客户端设置里。
final class ERDTab: TabController, NSTableViewDataSource, NSTableViewDelegate, NSSearchFieldDelegate {
    private let sceneView = SceneView(fit: .zoomPan)
    private let list = NSTableView()
    private let search = NSSearchField()
    private let status = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)
    private let zoomLabel = NSTextField.label("100%", font: Theme.smallFont, color: .secondaryLabelColor)
    private let typesBox = NSButton(checkboxWithTitle: tr("mac.erd.showTypes"), target: nil, action: nil)
    private let compactBox = NSButton(checkboxWithTitle: tr("mac.erd.compact"), target: nil, action: nil)
    private let spin = spinner()

    private var allTables: [String] = []
    private var selected = Set<String>()
    private var infos: [String: JSON] = [:]
    private var nodes: JSON = [:]
    private var fks: [JSON] = []
    private var positions: [String: [Double]] = [:]
    private let edgeThrottle = Throttler(ms: 30)
    private let rebuildDebounce = Debouncer(ms: 350)
    private var renderSeq = 0
    private var firstFit = true
    private static let defaultLimit = 40

    private var db: String { tab.params["database"].str }
    private var catalog: String { tab.params["catalog"].str }
    private var layoutKey: String { "\(tab.server)/\(tab.connectionId)/\(db)" }

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        // 左侧表清单
        search.placeholderString = tr("erd.filter")
        search.delegate = self
        let col = NSTableColumn(identifier: .init("t"))
        list.addTableColumn(col)
        list.headerView = nil
        list.rowHeight = Theme.s(22)
        list.dataSource = self
        list.delegate = self
        list.style = .plain
        let ls = NSScrollView()
        ls.documentView = list
        ls.hasVerticalScroller = true
        ls.drawsBackground = false
        let all = Button(title: tr("erd.selectAll")) { [weak self] in self?.selectAll(true) }
        let none = Button(title: tr("erd.selectNone")) { [weak self] in self?.selectAll(false) }
        for b in [all, none] { b.controlSize = .small; b.bezelStyle = .recessed }
        typesBox.state = (tab.params["show_types"].bool ?? true) ? .on : .off
        compactBox.state = tab.params["compact"].boolValue ? .on : .off
        for b in [typesBox, compactBox] { b.target = self; b.action = #selector(optionsChanged); b.controlSize = .small; b.font = Theme.smallFont }
        let side = vstack([search, hstack([all, none, spacer()], spacing: 4), ls, typesBox, compactBox], spacing: 6)
        side.edgeInsets = NSEdgeInsets(top: 8, left: 8, bottom: 8, right: 8)
        for x in side.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: side.widthAnchor, constant: -16).isActive = true }
        let sideBox = ColorView(color: .windowBackgroundColor)
        sideBox.pin(side)
        sideBox.translatesAutoresizingMaskIntoConstraints = false
        sideBox.widthAnchor.constraint(equalToConstant: Theme.s(220)).isActive = true

        // 工具栏
        let bar = ToolbarView()
        let refresh = IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in self?.reload() }
        let fit = IconButton(icon: "fit", tooltip: tr("erd.fit")) { [weak self] in self?.sceneView.zoomToFit() }
        let zin = IconButton(icon: "zoom-in", tooltip: tr("erd.zoomIn")) { [weak self] in self?.sceneView.zoomBy(1.2) }
        let zout = IconButton(icon: "zoom-out", tooltip: tr("erd.zoomOut")) { [weak self] in self?.sceneView.zoomBy(1 / 1.2) }
        let resetLayout = IconButton(icon: "refresh", tooltip: tr("mac.erd.resetLayout")) { [weak self] in self?.resetLayout() }
        resetLayout.iconName = "undo"
        let png = Button(title: tr("erd.exportPng")) { [weak self] in self?.exportPNG() }
        let svg = Button(title: tr("erd.exportSvg")) { [weak self] in self?.exportSVG() }
        for b in [png, svg] { b.controlSize = .small; b.image = Icons.image("download", size: 12); b.imagePosition = .imageLeading }
        bar.add(refresh, fit, zout, zoomLabel, zin, resetLayout, spin, status)
        bar.flexible()
        bar.add(png, svg)
        sceneView.onZoom = { [weak self] z in self?.zoomLabel.stringValue = "\(Int((z * 100).rounded()))%" }
        sceneView.onDragID = { [weak self] id, off, ended in self?.dragged(id, off, ended) }
        // 深浅色切换：按新主题重新出图
        Theme.changed.on(self) { [weak self] in
            guard let self, self.sceneView.scene != nil else { return }
            Task { await self.render(self.allTables.filter { self.selected.contains($0) }) }
        }

        let main = vstack([bar, sceneView], spacing: 0)
        for x in main.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: main.widthAnchor).isActive = true }
        let row = hstack([sideBox, vline(), main], spacing: 0, align: .top)
        for x in row.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.heightAnchor.constraint(equalTo: row.heightAnchor).isActive = true }
        root.pin(row)
        view = root
        let saved = ClientSettings.shared.raw["layouts"][layoutKey]
        for (k, v) in saved.object?.pairs ?? [] { let a = v.arrayValue.compactMap { $0.double }; if a.count == 2 { positions[k] = a } }
        Task { await loadList() }
    }

    /// 按标签页所在的外观出图（与窗口一致，离屏自测时也对）。
    private var theme: String { view.effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua ? "dark" : "light" }

    // MARK: 表清单

    private func loadList() async {
        guard let c = await ensureConn() else { return }
        spin.startAnimation(nil)
        do {
            let r = try await API.get(tab.server, "/connections/\(c.id)/databases/\(API.seg(db))/objects", catalog.isEmpty ? [:] : ["catalog": catalog])
            allTables = r["tables"].arrayValue.map { $0["name"].str }
            if let saved = tab.params["tables"].array {
                let have = Set(allTables)
                selected = Set(saved.map { $0.str }.filter { have.contains($0) })
            } else {
                selected = Set(allTables.prefix(ERDTab.defaultLimit))
                if allTables.count > ERDTab.defaultLimit { status.stringValue = tr("erd.limited", ["total": String(allTables.count), "n": String(ERDTab.defaultLimit)]) }
            }
            list.reloadData()
            await build()
        } catch {
            status.stringValue = errorText(error)
        }
        spin.stopAnimation(nil)
    }

    private var visibleTables: [String] {
        let q = search.stringValue.trimmingCharacters(in: .whitespaces).lowercased()
        return q.isEmpty ? allTables : allTables.filter { $0.lowercased().contains(q) }
    }

    func controlTextDidChange(_ obj: Notification) { list.reloadData() }

    func numberOfRows(in tableView: NSTableView) -> Int { visibleTables.count }

    func tableView(_ tableView: NSTableView, viewFor col: NSTableColumn?, row: Int) -> NSView? {
        let name = visibleTables[row]
        let b = NSButton(checkboxWithTitle: name, target: self, action: #selector(toggleTable(_:)))
        b.state = selected.contains(name) ? .on : .off
        b.font = Theme.font
        b.identifier = .init(name)
        let cell = NSTableCellView()
        cell.pin(b, insets: NSEdgeInsets(top: 1, left: 4, bottom: 1, right: 4))
        return cell
    }

    @objc private func toggleTable(_ b: NSButton) {
        guard let n = b.identifier?.rawValue else { return }
        if b.state == .on { selected.insert(n) } else { selected.remove(n) }
        selectionChanged()
    }

    private func selectAll(_ on: Bool) {
        let vis = visibleTables
        if on { selected.formUnion(vis) } else { selected.subtract(vis) }
        list.reloadData()
        selectionChanged()
    }

    private func selectionChanged() {
        setParam("tables", JSON(allTables.filter { selected.contains($0) }))
        rebuildDebounce.call { [weak self] in Task { await self?.build() } }
    }

    @objc private func optionsChanged() {
        setParam("show_types", JSON(typesBox.state == .on))
        setParam("compact", JSON(compactBox.state == .on))
        Task { await build() }
    }

    private func reload() {
        infos.removeAll()
        Task { await loadList() }
    }

    // MARK: 排版

    /// 取选中表的结构（并发 6 个），交给核心 render.erd 排版。
    private func build() async {
        guard let c = conn else { return }
        renderSeq += 1
        let seq = renderSeq
        let names = allTables.filter { selected.contains($0) }
        let need = names.filter { infos[$0] == nil }
        spin.startAnimation(nil)
        if !need.isEmpty {
            var done = 0
            status.stringValue = tr("erd.fetching", ["done": "0", "total": String(need.count)])
            let server = tab.server, cat = catalog
            let query: [String: String] = cat.isEmpty ? [:] : ["catalog": cat]
            let jobs = need.map { n in (n, "/connections/\(c.id)/databases/\(API.seg(db))/tables/\(API.seg(n))") }
            // 每批 6 个并发
            var start = 0
            while start < jobs.count {
                let batch = jobs[start..<min(start + 6, jobs.count)]
                start += batch.count
                let tasks = batch.map { job in Task { @MainActor in (job.0, try? await API.get(server, job.1, query)) } }
                for t in tasks {
                    let (n, info) = await t.value
                    if let info { infos[n] = info }
                    done += 1
                    status.stringValue = tr("erd.fetching", ["done": String(done), "total": String(need.count)])
                }
            }
        }
        guard seq == renderSeq else { return }
        await render(names)
        spin.stopAnimation(nil)
    }

    private func erdParams(_ names: [String]) -> JSON {
        let set = Set(names)
        var tables: [JSON] = []
        fks = []
        for n in names {
            guard let ti = infos[n] else { continue }
            var fkCols = Set<String>()
            for fk in ti["foreign_keys"].arrayValue {
                fk["columns"].stringArray.forEach { fkCols.insert($0) }
                let to = fk["ref_table"].str
                if set.contains(to) && (fk["ref_database"].str.isEmpty || fk["ref_database"].str == db) {
                    fks.append(["from": JSON(n), "from_cols": fk["columns"], "to": JSON(to), "to_cols": fk["ref_columns"], "name": fk["name"]])
                }
            }
            let cols: [JSON] = ti["columns"].arrayValue.map { col in
                ["name": col["name"], "type": col["type"], "pk": JSON(col["primary_key"].boolValue), "fk": JSON(fkCols.contains(col["name"].str)), "nullable": col["nullable"]]
            }
            tables.append(["key": JSON(n), "name": JSON(n), "columns": .array(cols)])
        }
        var pos = JSONObject()
        for (k, v) in positions where set.contains(k) { pos[k] = JSON(v.map { JSON($0) }) }
        return ["tables": .array(tables), "fks": .array(fks), "positions": .object(pos), "theme": JSON(theme),
                "options": ["show_types": JSON(typesBox.state == .on), "compact": JSON(compactBox.state == .on)]]
    }

    private func render(_ names: [String]) async {
        guard !names.isEmpty else {
            sceneView.scene = nil
            status.stringValue = tr("erd.noneSelected")
            return
        }
        do {
            let r = try await Core.shared.call("render.erd", erdParams(names))
            nodes = r["nodes"]
            // 核心补齐了 from_y / to_y / nullable / label 的外键列表：拖动时原样交给 render.erd_edges
            if r["fks"].isArray { fks = r["fks"].arrayValue }
            sceneView.offsets = [:]
            sceneView.edges = nil
            sceneView.scene = Scene(r["scene"])
            status.stringValue = tr("mac.erd.count", n: names.count)
            if firstFit { firstFit = false; DispatchQueue.main.async { [weak self] in MainActor.assumeIsolated { self?.sceneView.zoomToFit() } } }
        } catch {
            status.stringValue = errorText(error)
        }
    }

    // MARK: 拖动

    private func dragged(_ id: String, _ off: CGPoint, _ ended: Bool) {
        var n = nodes
        let base = nodes[id].arrayValue.compactMap { $0.double }
        guard base.count == 4 else { return }
        n[id] = JSON([JSON(base[0] + Double(off.x)), JSON(base[1] + Double(off.y)), JSON(base[2]), JSON(base[3])])
        if ended {
            positions[id] = [base[0] + Double(off.x), base[1] + Double(off.y)]
            saveLayout()
            Task { await render(allTables.filter { selected.contains($0) }) }
            return
        }
        let p: JSON = ["nodes": n, "fks": .array(fks), "theme": JSON(theme)]
        edgeThrottle.call { [weak self] in
            Task { @MainActor [weak self] in
                guard let r = try? await Core.shared.call("render.erd_edges", p) else { return }
                self?.sceneView.edges = Scene(r["scene"])
            }
        }
    }

    /// 布局存在客户端设置的 layouts 里（按「服务器/连接/库」，docs/desktop.md §9.6）。
    private func saveLayout() {
        var mine = JSONObject()
        for (k, v) in positions { mine[k] = JSON(v.map { JSON($0) }) }
        ClientSettings.shared.setEntry("layouts", layoutKey, mine.isEmpty ? .null : .object(mine))
    }

    private func resetLayout() {
        positions.removeAll()
        saveLayout()
        firstFit = true
        Task { await render(allTables.filter { selected.contains($0) }) }
    }

    // MARK: 导出

    private func exportPNG() {
        guard let s = sceneView.scene, let w = view.window else { return }
        let p = NSSavePanel()
        p.nameFieldStringValue = "\(db)-er.png"
        p.allow(extensions: ["png"])
        p.beginSheetModal(for: w) { r in
            guard r == .OK, let url = p.url else { return }
            MainActor.assumeIsolated {
                // 画到位图后由界面保存（核心不做栅格化，docs/desktop.md §8.5）
                if let data = s.png(scale: 2, background: self.theme == "dark" ? .black : .white) { try? data.write(to: url, options: .atomic) }
            }
        }
    }

    private func exportSVG() {
        guard let w = view.window else { return }
        let params = erdParams(allTables.filter { selected.contains($0) })
        let p = NSSavePanel()
        p.nameFieldStringValue = "\(db)-er.svg"
        p.allow(extensions: ["svg"])
        p.beginSheetModal(for: w) { r in
            guard r == .OK, let url = p.url else { return }
            Task { @MainActor in
                do {
                    let s = try await Core.shared.call("render.erd_svg", params)
                    _ = try await Core.shared.call("file.write_text", ["path": JSON(url.path), "text": s["svg"]])
                } catch { Toast.error(error, in: w) }
            }
        }
    }
}
