using System.Windows;
using System.Windows.Controls;
using System.Windows.Documents;
using System.Windows.Input;
using Microsoft.Win32;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 报告标签（网页版 ReportTab.vue，spec §16.7、§24.9）：
/// 阅读——标题、更新时间、Markdown 正文原生渲染，图表、结果表、图按保存时的快照显示；
/// 编辑——左边 Markdown、右边实时预览（快照里没有的新引用现取），可以插入引用块，Ctrl+S 保存，有改动时标签显示圆点、关闭前确认；
/// 公开链接（创建者或空间管理员）；导出单文件 HTML（render.report_html）、PDF（系统打印，原生排版）、Markdown（export.md）；删除。
/// </summary>
internal sealed class ReportTab : TabPage
{
    public override string Kind => "report";
    public override string Icon => "report";
    public string ReportId = "";

    private JObj? report;
    private string error = "";
    private bool editing, saving, exporting, closed;
    private Region bar = null!, content = null!;
    private Field? titleField;
    private ReportMarkdownEditor? editor;
    private MarkdownView? preview;
    private System.Windows.Threading.DispatcherTimer? previewTimer;
    /// <summary>编辑预览里的引用块按「类型|ID|说明|第几个」复用（打字时不必每次重取、重画图表）</summary>
    private readonly Dictionary<string, FrameworkElement> blockCache = new();
    private readonly Dictionary<string, int> blockSeen = new();
    private bool blockSeenReset;

    public static string KeyOf(string server, string id) => $"report:{server}:{id}";

    private ServerInfo? Srv => AppState.Server(ServerId);
    private WorkspaceInfo? Ws => AppState.Workspace(ServerId, WorkspaceId.Length > 0 ? WorkspaceId : report?.Str("workspace_id") ?? "");
    private bool CanEdit => Ws?.AtLeast("member") ?? false;
    private bool CanManage => report != null && ReportsModule.CanManage(Srv, Ws, report);

    protected override FrameworkElement Build()
    {
        bar = new Region(BuildBar);
        bar.MinHeight = 38;
        content = new Region(BuildContent);
        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.Children.Add(K.Box(bar, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1)));
        Grid.SetRow(content, 1);
        root.Children.Add(content);
        root.SetResourceReference(Panel.BackgroundProperty, TK.Bg);
        ReportsModule.Changed.Watch(this, () =>
        {
            // 别处改了这份报告（智能体写报告等）：没在编辑时重新取
            if (!closed && !editing && ReportsModule.LastServer == ServerId && ReportsModule.LastId == ReportId) Ui.Run(Load);
        });
        Ui.Run(Load);
        return root;
    }

    private async Task Load()
    {
        error = "";
        try
        {
            var r = await Core.Get(ServerId, "/reports/" + ReportId);
            report = r.Obj("report") ?? throw new CoreError("not_found", L.T("agent.block.missing"));
            if (WorkspaceId.Length == 0) WorkspaceId = report.Str("workspace_id");
            SetTitle(report.Str("title"));
        }
        catch (Exception e)
        {
            if (report == null) error = Errors.Text(e);
            else Toast.Error(e);
        }
        if (closed || editing) return;
        // 编辑中不重排（工具栏里的标题框会换父元素、丢焦点）；阅读时工具栏与正文都按新内容重排
        bar.Refresh();
        content.Refresh();
    }

    // ================= 工具栏 =================

    private UIElement BuildBar()
    {
        var row = editing ? EditBar() : ReadBar();
        row.Margin = new Thickness(10, 4, 8, 4);
        return row;
    }

    private Flex ReadBar()
    {
        var r = report;
        var title = K.Semi(r?.Str("title") ?? Title, 12.5);
        title.MaxWidth = 420;
        var missing = r?.ObjOrEmpty("snapshot").ArrOrEmpty("missing").Count ?? 0;
        Btn? exportBtn = null;
        exportBtn = K.ToolButton(L.T("reports.export"), "download", () => K.ShowMenuBelow(exportBtn!, new MenuSpec?[]
        {
            new(L.T("reports.exportHTML"), () => Ui.Run(ExportHtml), "download"),
            new(L.T("reports.exportPDF"), () => Ui.Run(ExportPdf), "page"),
            new(L.T("reports.exportMD"), () => Ui.Run(ExportMarkdown), "markdown"),
        }));
        if (exporting) exportBtn.Child = K.Row(5, K.Spin(13), K.Label(L.T("reports.export")));
        exportBtn.IsEnabled = r != null && !exporting;
        Btn? more = null;
        more = K.IconButton("more", L.T("common.more"), () => K.ShowMenuBelow(more!, new MenuSpec?[]
        {
            new(L.T("common.refresh"), () => Ui.Run(Load), "refresh"),
            CanManage ? MenuSpec.Sep : null,
            CanManage ? new MenuSpec(L.T("common.delete"), () => Ui.Run(Delete), "trash", Danger: true) : null,
        }));
        return K.Row(6,
            K.Icon("report", 15, TK.Text2), title,
            r?.Obj("share") != null ? ReportsModule.IconBadge("link", L.T("reports.shared"), TK.Accent, TK.AccentSoft) : null,
            missing > 0 ? K.Badge(L.T("reports.missingN", "n", missing), TK.Warning, TK.WarningSoft) : null,
            K.Spacer(),
            r != null && CanEdit ? K.ToolButton(L.T("common.edit"), "edit", StartEdit) : null,
            CanManage ? K.ToolButton(L.T("reports.share"), "share", Share) : null,
            exportBtn,
            more);
    }

    private Btn? saveBtn;

    /// <summary>保存按钮的进行中状态（只改按钮本身，不重排工具栏）</summary>
    private void UpdateSaveButton()
    {
        if (saveBtn == null) return;
        saveBtn.IsEnabled = !saving;
        saveBtn.Child = saving ? K.Row(6, K.Spin(12), K.Label(L.T("common.save"), 12, FontWeights.SemiBold)) : K.Label(L.T("common.save"), 12, FontWeights.SemiBold);
    }

    private Flex EditBar()
    {
        var save = K.Primary(L.T("common.save"), () => Ui.Run(Save));
        K.Tip(save, L.T("common.save") + " (Ctrl+S)");
        saveBtn = save;
        UpdateSaveButton();
        Btn? insert = null;
        insert = K.ToolButton(L.T("win.reports.insert"), "plus", () => K.ShowMenuBelow(insert!, new MenuSpec?[]
        {
            new(L.T("agent.block.chart") + "…", () => Insert("chart"), "chart"),
            new(L.T("agent.block.table") + "…", () => Insert("table"), "table"),
            new(L.T("agent.block.diagram") + "…", () => Insert("diagram"), "flowchart"),
            MenuSpec.Sep,
            new(L.T("win.reports.insertMermaid"), () => editor?.InsertBlock("```mermaid\nflowchart LR\n  A --> B\n```"), "code"),
        }), L.T("win.reports.insertRef"));
        return K.Row(6,
            K.Icon("edit", 15, TK.Text2),
            K.Width(titleField!, 420),
            K.Spacer(),
            insert,
            K.Info(L.T("reports.syntaxHint")),
            K.Gap(4),
            K.Button(L.T("common.cancel"), CancelEdit, kind: BtnKind.Ghost),
            save);
    }

    // ================= 内容 =================

    private UIElement BuildContent()
    {
        if (report == null)
        {
            if (error.Length == 0) return K.Center(K.Spin(18));
            var col = K.Col(10, K.Center(K.Icon("report", 28, TK.Text3)), K.Center(K.Error(error)), K.Center(K.Button(L.T("common.retry"), () => Ui.Run(Load), "refresh")));
            col.VerticalAlignment = VerticalAlignment.Center;
            col.Margin = new Thickness(24);
            return col;
        }
        return editing ? EditView() : ReadView(report);
    }

    private FrameworkElement ReadView(JObj r)
    {
        var title = K.Text(r.Str("title"), 24, TK.Text, FontWeights.SemiBold, wrap: true);
        var meta = K.Faint(L.T("reports.updatedAt", "t", ReportsModule.Date(r.Num("updated_at"), true)), 12);
        meta.Margin = new Thickness(0, 4, 0, 22);
        UIElement body;
        if (r.Str("body").Trim().Length == 0) body = K.Text(L.T("reports.emptyBody"), 13, TK.Text3, wrap: true);
        else
        {
            var md = new MarkdownView { Server = ServerId, BaseSize = 14, LemiBlock = b => LemiBlock(b, false) };
            md.SetMarkdown(r.Str("body"));
            body = md;
        }
        // 横向拉伸 + 最大宽度：窄时占满，宽时最宽 860 并居中（同网页版 .doc 的 max-width + margin: auto）
        var doc = K.Col(0, title, meta, body);
        doc.MaxWidth = 860;
        doc.Margin = new Thickness(40, 30, 40, 64);
        var host = new Border { Child = doc };
        return ReportsModule.Scroll(host);
    }

    private FrameworkElement EditView()
    {
        var g = new Grid();
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star), MinWidth = 240 });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star), MinWidth = 240 });
        Region.Detach(editor);
        g.Children.Add(editor!);
        var split = new GridSplitter { Width = 5, HorizontalAlignment = HorizontalAlignment.Stretch, ResizeBehavior = GridResizeBehavior.PreviousAndNext, Focusable = false };
        split.SetResourceReference(Control.BackgroundProperty, TK.Border);
        Grid.SetColumn(split, 1);
        g.Children.Add(split);
        var doc = K.Col(0, preview!);
        doc.MaxWidth = 760;
        doc.Margin = new Thickness(24, 20, 24, 40);
        var sv = ReportsModule.Scroll(new Border { Child = doc });
        var pane = K.Bg(new Border { Child = sv }, TK.BgAlt);
        Grid.SetColumn(pane, 2);
        g.Children.Add(pane);
        return g;
    }

    /// <summary>
    /// 引用块：阅读时只用保存时的快照（引用不到显示「内容缺失」）；编辑预览里快照没有的（新加的引用）按 ID 现取，
    /// 保存时服务端会把它们做成快照。
    /// </summary>
    private FrameworkElement? LemiBlock(JObj blk, bool preview)
    {
        var id = blk.Str("id");
        if (id.Length == 0) return null;
        var kind = blk.Str("kind");
        var caption = blk.Str("caption");
        if (!preview) return BuildLemi(kind, id, caption, false);
        // 预览：同一次排版里第几次出现（同一个引用写两遍时各用各的）
        if (!blockSeenReset)
        {
            blockSeenReset = true;
            Ui.Post(() =>
            {
                blockSeen.Clear();
                blockSeenReset = false;
            });
        }
        var baseKey = kind + "|" + id + "|" + caption;
        blockSeen.TryGetValue(baseKey, out var n);
        blockSeen[baseKey] = n + 1;
        var key = baseKey + "|" + n;
        if (!blockCache.TryGetValue(key, out var el))
        {
            el = BuildLemi(kind, id, caption, true);
            if (el == null) return null;
            blockCache[key] = el;
        }
        if (el.Parent is BlockUIContainer old) old.Child = null;
        else Region.Detach(el);
        return el;
    }

    private FrameworkElement? BuildLemi(string kind, string id, string caption, bool live)
    {
        var snap = report?.ObjOrEmpty("snapshot") ?? new JObj();
        switch (kind)
        {
            case "chart":
            {
                var v = snap.ObjOrEmpty("charts").Obj(id);
                if (v == null && !live) return ReportsModule.MissingBlock(kind, caption);
                ChartBlock block;
                if (v != null)
                {
                    // 快照里的图表不提供「重新执行刷新」（刷新不会改到报告的快照，同网页版）
                    var c = v.Clone();
                    c["refreshable"] = false;
                    block = new ChartBlock(ServerId, id, c);
                }
                else block = new ChartBlock(ServerId, id);
                return ReportsModule.WithCaption(block, caption);
            }
            case "diagram":
            {
                var v = snap.ObjOrEmpty("diagrams").Obj(id);
                if (v == null && !live) return ReportsModule.MissingBlock(kind, caption);
                // 快照里有源码就直接画；没有（新加的引用）时 DiagramBlock 按 ID 现取
                var block = new DiagramBlock(ServerId, id, v?.Str("code") ?? "");
                return ReportsModule.WithCaption(block, caption);
            }
            case "table":
            {
                var v = snap.ObjOrEmpty("tables").Obj(id);
                if (v == null && !live) return ReportsModule.MissingBlock(kind, caption);
                // 表头标题：结果自己的标题优先，其次是引用块的说明（同网页版 LemiBlock）
                if (v != null) return new ResultTableBlock(ServerId, id, v.Str("title").Length > 0 ? v.Str("title") : caption, v);
                return new ResultTableBlock(ServerId, id, caption);
            }
        }
        return null;
    }

    // ================= 编辑 =================

    private void StartEdit()
    {
        if (report == null || editing) return;
        titleField = new Field(report.Str("title"), L.T("reports.titleLabel"), fontSize: 12.5);
        titleField.Box.FontWeight = FontWeights.SemiBold;
        titleField.Changed += _ => UpdateDirty();
        editor = new ReportMarkdownEditor(report.Str("body"), L.T("reports.bodyPlaceholder"));
        editor.TextChanged += () =>
        {
            UpdateDirty();
            previewTimer?.Stop();
            previewTimer = Ui.After(350, () => preview?.SetMarkdown(editor?.Text ?? ""));
        };
        blockCache.Clear();
        preview = new MarkdownView { Server = ServerId, BaseSize = 13.5, LemiBlock = b => LemiBlock(b, true) };
        preview.SetMarkdown(report.Str("body"));
        editing = true;
        bar.Refresh();
        content.Refresh();
        editor.FocusEditor();
    }

    private void UpdateDirty()
    {
        Dirty = editing && report != null && titleField != null && editor != null &&
                (titleField.Text != report.Str("title") || editor.Text != report.Str("body"));
    }

    private void EndEdit()
    {
        editing = false;
        previewTimer?.Stop();
        editor = null;
        titleField = null;
        preview = null;
        blockCache.Clear();
        Dirty = false;
    }

    private void CancelEdit()
    {
        if (Dirty && !Dialogs.Confirm(L.T("reports.discardTitle"), L.T("reports.discardConfirm"), L.T("reports.discard"), true)) return;
        EndEdit();
        bar.Refresh();
        content.Refresh();
    }

    private async Task Save()
    {
        if (!editing || saving || report == null || editor == null || titleField == null) return;
        saving = true;
        UpdateSaveButton();
        try
        {
            var r = await Core.Put(ServerId, "/reports/" + ReportId, Json.O("title", titleField.Text, "body", editor.Text));
            report = r.Obj("report") ?? report;
            SetTitle(report.Str("title"));
            EndEdit();
            var warnings = r.Strs("warnings").Where(x => x.Length > 0).ToList();
            if (warnings.Count > 0) Toast.Info(string.Join("\n", warnings));
            else Toast.Success(L.T("common.saved"));
            ReportsModule.RaiseChanged(ServerId, "");
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            saving = false;
            if (!closed)
            {
                // 保存成功回到阅读视图；失败时留在编辑里，只恢复保存按钮（标题框与编辑器的焦点不动）
                if (editing) UpdateSaveButton();
                else
                {
                    bar.Refresh();
                    content.Refresh();
                }
            }
        }
    }

    private void Insert(string kind)
    {
        if (editor == null || report == null) return;
        var block = ReportInsertDialog.Ask(ServerId, WorkspaceId.Length > 0 ? WorkspaceId : report.Str("workspace_id"), report, kind, View);
        if (block != null) editor.InsertBlock(block);
    }

    // ================= 公开链接、删除 =================

    private void Share()
    {
        if (report == null || Srv is not { } s) return;
        if (ReportShareDialog.Open(s, report, View)) Ui.Run(async () =>
        {
            await Load();
            ReportsModule.RaiseChanged(ServerId, "");
        });
    }

    private async Task Delete()
    {
        if (report == null) return;
        if (!Dialogs.Confirm(L.T("reports.deleteTitle"), L.T("reports.deleteConfirm", "name", report.Str("title")), L.T("common.delete"), true)) return;
        try
        {
            await Core.Delete(ServerId, "/reports/" + ReportId);
            ReportsModule.RaiseChanged(ServerId, "");
            (MainWindow.Instance?.Workbench ?? Workbench.Current)?.Close(this, true);
        }
        catch (Exception e) { Toast.Error(e); }
    }

    // ================= 导出 =================

    private Window? OwnerWindow => Window.GetWindow(View);

    private string? AskPath(string ext, string filter)
    {
        var dlg = new SaveFileDialog { FileName = ReportsModule.SafeName(report?.Str("title") ?? "") + ext, Filter = filter, DefaultExt = ext, AddExtension = true, OverwritePrompt = true };
        return dlg.ShowDialog(OwnerWindow) == true ? dlg.FileName : null;
    }

    /// <summary>单文件 HTML：核心按快照生成（图表、图为内嵌 SVG，结果表为 HTML 表格；同网页版导出，浅色页面）</summary>
    private async Task ExportHtml()
    {
        if (report == null) return;
        var path = AskPath(".html", "HTML|*.html;*.htm");
        if (path == null) return;
        await Exporting(async () =>
        {
            var r = await Core.Obj("render.report_html", Json.O("report", report, "theme", "light", "lang", L.IsZh ? "zh-CN" : "en"));
            await Core.Call("file.write_text", Json.O("path", path, "text", r.Str("html")));
            Toast.Success(L.T("client.file.download_done", "path", path));
        });
    }

    /// <summary>Markdown：服务端的 export.md（表格内嵌为 Markdown 表格、图表附数据表、图为 mermaid 代码块）直接写到文件</summary>
    private async Task ExportMarkdown()
    {
        if (report == null) return;
        var path = AskPath(".md", "Markdown|*.md");
        if (path == null) return;
        await Exporting(async () =>
        {
            await Core.Call("file.api_to_file", Json.O("server", ServerId, "method", "GET", "path", $"/api/v1/reports/{ReportId}/export.md", "dest", path));
            Toast.Success(L.T("client.file.download_done", "path", path));
        });
    }

    /// <summary>PDF：系统打印（可选 Microsoft Print to PDF），打印的是原生排版的报告（浅色纸面）</summary>
    private async Task ExportPdf()
    {
        if (report == null) return;
        var r = report;
        await Exporting(() => ReportPrinter.Print(r));
    }

    private async Task Exporting(Func<Task> f)
    {
        if (exporting) return;
        exporting = true;
        bar.Refresh();
        try { await f(); }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            exporting = false;
            if (!closed) bar.Refresh();
        }
    }

    // ================= 标签 =================

    public override void OnKey(KeyEventArgs e)
    {
        // TabPage 自己有 Key 字段（标签的键），这里的按键要写全名
        var key = e.Key == System.Windows.Input.Key.System ? e.SystemKey : e.Key;
        if (editing && key == System.Windows.Input.Key.S && Keyboard.Modifiers.HasFlag(ModifierKeys.Control))
        {
            e.Handled = true;
            Ui.Run(Save);
        }
    }

    public override bool ConfirmClose()
    {
        if (!Dirty) return true;
        return Dialogs.Confirm(L.T("reports.discardTitle"), L.T("reports.discardConfirm"), L.T("reports.discard"), true);
    }

    public override string? Pending => Dirty ? L.T("win.reports.unsaved") : null;

    public override void OnClosed()
    {
        closed = true;
        previewTimer?.Stop();
        blockCache.Clear();
    }

    public override JObj Persist()
    {
        var o = base.Persist();
        o["report"] = ReportId;
        return o;
    }

    public override void Restore(JObj o)
    {
        ReportId = o.Str("report");
        if (Key.Length == 0 && ReportId.Length > 0) Key = KeyOf(ServerId, ReportId);
    }
}
