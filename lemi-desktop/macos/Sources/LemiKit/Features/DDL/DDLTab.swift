import AppKit

/// DDL 标签（网页版 modules/ddl/DdlTab.vue）：取对象的创建语句，只读高亮显示；可复制、在控制台打开。
final class DDLTab: TabController {
    private let editor = CodeEditor(lineNumbers: true, editable: false)
    private let status = NSTextField.label("", font: Theme.smallFont, color: .secondaryLabelColor)

    override func loadView() {
        let root = ColorView(color: .textBackgroundColor)
        let bar = ToolbarView()
        let refresh = IconButton(icon: "refresh", tooltip: tr("common.refresh")) { [weak self] in self?.load() }
        let copy = IconButton(icon: "copy", tooltip: tr("common.copy")) { [weak self] in
            guard let self else { return }
            Clipboard.copy(self.editor.string)
            Toast.show(tr("common.copied"), in: self.view.window)
        }
        let console = IconButton(icon: "terminal", tooltip: tr("table.openConsole")) { [weak self] in
            guard let self, let c = self.conn else { return }
            Open.console(self.tab.server, self.tab.workspace, c, db: self.tab.params["database"].str, catalog: self.tab.params["catalog"].str, sql: self.editor.string)
        }
        let name = NSTextField.label(tab.params["name"].str, font: Theme.boldFont)
        let kind = Badge(tab.params["kind"].str.uppercased())
        bar.add(name, kind, status)
        bar.flexible()
        bar.add(refresh, copy, console)
        let v = vstack([bar, editor], spacing: 0)
        for x in v.arrangedSubviews { x.translatesAutoresizingMaskIntoConstraints = false; x.widthAnchor.constraint(equalTo: v.widthAnchor).isActive = true }
        root.pin(v)
        view = root
        load()
    }

    private func load() {
        Task {
            guard let c = await ensureConn() else { return }
            editor.language = language
            status.stringValue = tr("common.loading")
            var q = ["db": tab.params["database"].str, "kind": tab.params["kind"].str, "name": tab.params["name"].str]
            if !tab.params["catalog"].str.isEmpty { q["catalog"] = tab.params["catalog"].str }
            do {
                let r = try await API.get(tab.server, "/connections/\(c.id)/ddl", q)
                editor.string = r["ddl"].str
                status.stringValue = ""
            } catch {
                status.stringValue = errorText(error)
                status.textColor = Palette.color("danger")
            }
        }
    }
}
