using System.Windows;
using System.Windows.Controls;
using System.Windows.Documents;
using System.Windows.Input;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// Redis 键视图（网页版 KeyView.vue，docs/drivers/redis.md §8）：表格标签的专用视图（DriverUi.Spec.DataView）。
/// 上方键信息（类型、TTL 可改、编码、内存、长度）与键操作（刷新、改名、删除、导出导入、在控制台打开），下方按类型：
/// string 值编辑器；hash / list / set / zset 表格编辑（字段 / 成员模式过滤、按分数排序、列表插入首尾）；
/// stream 条目表格 + 消费组侧栏；ReJSON 树编辑；其他类型只读说明。
/// 读走 /data/query（{result, key_info}，游标或偏移分页），写一律走 /data/apply（先 dry_run 看命令再执行；服务端 WATCH + MULTI，带旧值核对）。
/// </summary>
internal sealed class RedisKeyView : Border
{
    private readonly DataViewContext ctx;
    /// <summary>自测：用传入的数据显示，不访问网络</summary>
    private readonly bool offline;

    // ---------- 数据与状态 ----------
    private JObj? result, info;
    private bool loading, gone, submitting, started, showGroups = true;
    private string error = "";
    private string sortDir = "asc";
    /// <summary>当前这一页用的过滤条件（有过滤时 zset 按扫描顺序，不能按分数排序）</summary>
    private string appliedWhere = "";
    private int limit = 500, offset, rowBase, changes, loadSeq;
    private string cursor = "";
    private readonly Stack<(string Cursor, int Base)> cursorStack = new();
    private bool editorDirty;

    // ---------- 界面 ----------
    private readonly Region header, subBar, status;
    private readonly Border body = new();
    private readonly DataGridView grid = new();
    private readonly Field filter;
    private readonly RedisStreamGroups groupsPanel = new();
    private readonly FrameworkElement collectionView;
    private RedisStringEditor? stringEditor;
    private RedisJsonEditor? jsonEditor;

    public RedisKeyView(DataViewContext ctx) : this(ctx, false) { }

    private RedisKeyView(DataViewContext ctx, bool offline)
    {
        this.ctx = ctx;
        this.offline = offline;
        SetResourceReference(BackgroundProperty, TK.Bg);
        header = new Region(BuildHeader, false);
        subBar = new Region(BuildSubBar, false);
        status = new Region(BuildStatus, false);
        filter = new Field("", L.T("redis.table.filterPh"), mono: true) { MinWidth = 120 };
        filter.Box.BorderThickness = new Thickness(0);
        filter.Box.Background = System.Windows.Media.Brushes.Transparent;
        filter.Submitted += () => Ui.Run(() => Load());
        filter.Escaped += () =>
        {
            if (filter.Text.Length == 0) return;
            filter.Text = "";
            Ui.Run(() => Load());
        };
        AutomationProperties2.SetName(filter.Box, L.T("redis.table.filterPh"));

        grid.QueryLanguage = ctx.Conn?.Language ?? "redis";
        grid.SubmitRequested = () => Ui.Run(() => SubmitGrid(false));
        grid.LoadFull = LoadFullCell;
        grid.ChangesChanged += n =>
        {
            changes = n;
            UpdateDirty();
            subBar.Invalidate();
            status.Invalidate();
        };
        groupsPanel.CreateRequested += CreateGroup;
        groupsPanel.DestroyRequested += name => Ui.Run(() => DestroyGroup(name));
        // 智能体读写这个视图（网页版 registerTabState）
        ctx.ReadState = AgentState;
        ctx.UpdateView = UpdateForAgent;

        // 集合类型的布局：工具栏 / 表格（+ 消费组侧栏）/ 状态栏
        var middle = new Grid();
        middle.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        middle.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        middle.Children.Add(grid);
        Grid.SetColumn(groupsPanel, 1);
        middle.Children.Add(groupsPanel);
        var coll = new Grid();
        coll.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        coll.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        coll.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        coll.Children.Add(subBar);
        Grid.SetRow(middle, 1);
        coll.Children.Add(middle);
        Grid.SetRow(status, 2);
        coll.Children.Add(status);
        collectionView = coll;

        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.Children.Add(header);
        Grid.SetRow(body, 1);
        root.Children.Add(body);
        Child = root;
        PreviewKeyDown += OnKey;
        Loaded += (_, _) =>
        {
            if (started || offline) return;
            started = true;
            Ui.Run(() => Load(force: true));
        };
        header.Refresh();
        body.Child = Center(K.Spin(18));
    }

    /// <summary>自测与截图：用已经取到的 /data/query 响应构造（不访问网络，按钮不发请求）</summary>
    public static RedisKeyView Sample(DataViewContext ctx, JObj page)
    {
        var v = new RedisKeyView(ctx, true);
        v.result = page.Obj("result") ?? new JObj();
        v.info = page.Obj("key_info");
        v.Render();
        return v;
    }

    // ================= 派生状态 =================

    private ConnInfo Conn => ctx.Conn;
    private string Db => ctx.Db.Length > 0 ? ctx.Db : "0";
    private string Key => ctx.Table;
    private string Kind => RedisModel.KindOf(info?.Str("type"));
    private bool Collection => RedisModel.IsCollection(Kind);
    private bool Editable => result?.ObjOrEmpty("editable").Bool("ok") == true && Conn.CanWrite;
    private bool SupportsWhere => Kind is "hash" or "set" or "zset";
    private bool SupportsOrder => Kind == "stream" || Kind == "zset" && appliedWhere.Length == 0;
    private bool GridEditable => Editable && Kind is "hash" or "list" or "set" or "zset";
    private List<string> KeyCols => result?.ObjOrEmpty("editable").Strs("key") ?? new List<string>();
    private bool CursorPaging => cursor.Length > 0 || (result?.Str("cursor").Length ?? 0) > 0;
    private int RowOffset => CursorPaging ? rowBase : offset;
    private bool CanPrev => CursorPaging ? cursorStack.Count > 0 : offset > 0;
    private int RowsCount => result?.ArrOrEmpty("rows").Count ?? 0;
    private string Api => $"/connections/{Conn.Id}";

    private string OrderBy()
    {
        if (Kind == "stream") return "id:" + sortDir;
        if (Kind == "zset" && filter.Text.Trim().Length == 0) return "score:" + sortDir;
        return "";
    }

    private void UpdateDirty()
    {
        if (ctx.Tab != null) ctx.Tab.Dirty = changes > 0 || editorDirty;
    }

    // ================= 加载 =================

    /// <summary>有没提交的修改时先确认放弃</summary>
    private bool ConfirmDiscard()
    {
        if (changes <= 0 && !editorDirty) return true;
        return Dialogs.Confirm(L.T("table.discardTitle"), L.T("table.discardHint", "n", changes > 0 ? changes : 1), L.T("table.discard"), true);
    }

    /// <summary>取当前页：keep 保留分页位置（刷新、翻页、提交后）；force 不问未提交的修改</summary>
    public async Task Load(bool keep = false, bool force = false)
    {
        if (offline || Key.Length == 0) return;
        if (!force && !ConfirmDiscard()) return;
        if (!keep)
        {
            offset = 0;
            cursor = "";
            cursorStack.Clear();
            rowBase = 0;
        }
        var seq = ++loadSeq;
        loading = true;
        error = "";
        header.Invalidate();
        try
        {
            var q = Json.O("db", Db, "table", Key, "limit", limit, "offset", offset);
            // 第一次加载还不知道类型：按类型才有的过滤与排序等拿到类型后再带
            var where = "";
            if (info != null)
            {
                if (SupportsWhere && filter.Text.Trim().Length > 0) q["where"] = where = filter.Text.Trim();
                if (OrderBy() is { Length: > 0 } ob) q["order_by"] = ob;
            }
            if (cursor.Length > 0) q["cursor"] = cursor;
            var r = await Core.Post(Conn.Server.Id, Api + "/data/query", q);
            if (seq != loadSeq) return;
            var first = info == null;
            result = r.Obj("result") ?? new JObj();
            info = r.Obj("key_info");
            appliedWhere = where;
            gone = false;
            editorDirty = false;
            // 带着过滤或倒序打开的：知道类型以后按它重新取
            if (first && info != null && (SupportsWhere && filter.Text.Trim().Length > 0 || OrderBy().EndsWith(":desc", StringComparison.Ordinal)))
            {
                loading = false;
                await Load(force: true);
                return;
            }
        }
        catch (Exception e)
        {
            if (seq != loadSeq) return;
            if (e is CoreError { Status: 404 })
            {
                gone = true;
                result = null;
            }
            else error = Errors.Text(e);
        }
        finally
        {
            if (seq == loadSeq)
            {
                loading = false;
                Render();
            }
        }
    }

    private void Page(int dir)
    {
        if (!ConfirmDiscard()) return;
        if (dir > 0)
        {
            var next = result?.Str("cursor") ?? "";
            if (next.Length > 0)
            {
                cursorStack.Push((cursor, rowBase));
                rowBase += RowsCount;
                cursor = next;
            }
            else offset += limit;
        }
        else if (cursorStack.Count > 0) (cursor, rowBase) = cursorStack.Pop();
        else offset = Math.Max(0, offset - limit);
        Ui.Run(() => Load(keep: true, force: true));
    }

    private void SetOrder(string dir)
    {
        if (dir == sortDir) return;
        if (!ConfirmDiscard())
        {
            subBar.Invalidate();
            return;
        }
        sortDir = dir;
        Ui.Run(() => Load(force: true));
    }

    /// <summary>被截断的值取完整值（POST /data/cell）</summary>
    private async Task<object?> LoadCell(string column, JObj key)
    {
        var r = await Core.Post(Conn.Server.Id, Api + "/data/cell", Json.O("db", Db, "table", Key, "column", column, "key", key));
        return r["value"];
    }

    private Task<object?> LoadFullCell(int r, int c)
    {
        var m = grid.Model;
        var key = new JObj();
        foreach (var k in KeyCols)
        {
            var i = RedisModel.IndexOf(m.Columns, k);
            key[k] = i < 0 ? null : r < m.OrigCount ? m.Original(r, i) : m.Value(r, i);
        }
        return LoadCell(m.Columns[c].EditName, key);
    }

    // ================= 智能体读写视图（网页版 KeyView 的 registerTabState） =================

    /// <summary>
    /// workspace_read_view：键、类型、TTL、过滤与排序、分页、未提交的修改、列与可见行样例；集合类型带表格里选中的字段 / 成员 / 元素
    /// （行号为显示的序号，含翻页偏移）
    /// </summary>
    private JObj AgentState(int maxRows)
    {
        var cols = result?.ArrOrEmpty("columns").Objs().Select(c => (object?)c.Str("name")).ToList() ?? new List<object?>();
        var rows = result?.ArrOrEmpty("rows") ?? new JArr();
        var sample = rows.Take(maxRows).Select(x => (object?)new JArr(((x as JArr) ?? new JArr()).Select(v => (object?)GridModel.Plain(v, "NULL", 500))));
        var st = Json.O("connection_id", Conn.Id, "db", Db, "table", Key, "where", appliedWhere, "order_by", OrderBy(), "offset", RowOffset,
            "total_loaded", rows.Count, "has_more", result?.Bool("has_more") ?? false, "pending_changes", changes, "columns", new JArr(cols),
            "visible_rows_sample", Json.O("columns", new JArr(cols), "rows", new JArr(sample)), "model", "keyvalue",
            "key_type", info?.Str("type"), "ttl", info?["ttl"]);
        if (result != null && IsCollection) st["selection"] = grid.SelectionJson(maxRows);
        if (error.Length > 0) st["error"] = error;
        else if (gone) st["error"] = L.T("redis.key.gone");
        return st;
    }

    private bool IsCollection => Kind is "hash" or "list" or "set" or "zset" or "stream";

    /// <summary>
    /// workspace_update_view：where 为字段 / 成员模式（hash、set、zset），order_by 带 desc 时倒序（zset 按分数、stream 按 ID），
    /// goto_row / scroll_to_row 为显示的行号；有没提交的修改时不改
    /// </summary>
    private async Task UpdateForAgent(JObj p)
    {
        if (changes > 0 || editorDirty) throw new InvalidOperationException(L.T("table.pendingBlocked", "n", Math.Max(1, changes)));
        if (p.Has("where")) filter.Text = p.Str("where");
        if (p.Has("order_by")) sortDir = p.Str("order_by").IndexOf("desc", StringComparison.OrdinalIgnoreCase) >= 0 ? "desc" : "asc";
        await Load(force: true);
        int? row = p.Has("goto_row") ? p.Int("goto_row") : p.Has("scroll_to_row") ? p.Int("scroll_to_row") : null;
        if (row != null && IsCollection) grid.ScrollToRow(Math.Max(0, row.Value - 1 - RowOffset));
    }

    // ================= 显示 =================

    private void Render()
    {
        header.Invalidate();
        if (error.Length > 0)
        {
            var box = RedisKit.ErrorBox(error, true);
            box.MaxWidth = 900;
            var col = K.Col(10, box, K.Left(K.Button(L.T("common.retry"), () => Ui.Run(() => Load(keep: true)), "refresh")));
            col.Margin = new Thickness(16);
            col.VerticalAlignment = VerticalAlignment.Top;
            col.HorizontalAlignment = HorizontalAlignment.Left;
            body.Child = col;
            return;
        }
        if (gone)
        {
            body.Child = RedisKit.State("key", L.T("redis.key.gone"), L.T("common.refresh"), "refresh", () => Ui.Run(() => Load(force: true)));
            return;
        }
        if (result == null || info == null)
        {
            body.Child = Center(K.Spin(18));
            return;
        }
        var first = result.ArrOrEmpty("rows").FirstOrDefault() is JArr row && row.Count > 0 ? row[0] : null;
        switch (Kind)
        {
            case "string":
                if (stringEditor == null)
                {
                    stringEditor = new RedisStringEditor();
                    stringEditor.LoadFull = () => LoadCell("value", new JObj());
                    stringEditor.SaveRequested += (v, old) => Ui.Run(() => SaveString(v, old));
                    stringEditor.DirtyChanged += d =>
                    {
                        editorDirty = d;
                        UpdateDirty();
                    };
                }
                if (offline) stringEditor.LoadFull = null;
                stringEditor.SetValue(first, Editable);
                body.Child = stringEditor;
                break;
            case "json":
                if (jsonEditor == null)
                {
                    jsonEditor = new RedisJsonEditor();
                    jsonEditor.LoadFull = () => LoadCell("json", new JObj());
                    jsonEditor.SaveRequested += (d, old) => Ui.Run(() => SaveJson(d, old));
                    jsonEditor.DirtyChanged += d =>
                    {
                        editorDirty = d;
                        UpdateDirty();
                    };
                }
                if (offline) jsonEditor.LoadFull = null;
                jsonEditor.SetValue(first, Editable);
                body.Child = jsonEditor;
                break;
            case "hash" or "list" or "set" or "zset" or "stream":
                ShowGrid();
                body.Child = collectionView;
                break;
            default:
                body.Child = RedisKit.State("key", L.T("redis.key.otherType", "type", info.Str("type")), L.T("table.openConsole"), "terminal", OpenConsole);
                break;
        }
        editorDirty = Kind == "string" ? stringEditor?.Dirty == true : Kind == "json" && jsonEditor?.Dirty == true;
        UpdateDirty();
    }

    private void ShowGrid()
    {
        if (result == null) return;
        var cols = result.ArrOrEmpty("columns").Objs().Select(GridColumn.From).ToList();
        foreach (var c in cols)
        {
            // Redis 的值没有 NULL：清空单元格写空串；列表的下标只读（同网页版 readonly-cols）
            c.Nullable = false;
            if (Kind == "list" && c.EditName == "index") c.ReadOnly = true;
        }
        var rows = result.ArrOrEmpty("rows").Select(x => (x as JArr)?.ToArray() ?? Array.Empty<object?>()).ToList();
        grid.RowOffset = RowOffset;
        grid.SetData(cols, rows, GridEditable, KeyCols, Key, Db);
        changes = 0;
        var isStream = Kind == "stream";
        groupsPanel.Visibility = isStream && showGroups ? Visibility.Visible : Visibility.Collapsed;
        if (isStream) groupsPanel.Set(info?.ObjOrEmpty("extra").ArrOrEmpty("groups").Objs() ?? Enumerable.Empty<JObj>(), Editable);
        subBar.Invalidate();
        status.Invalidate();
    }

    private static FrameworkElement Center(UIElement e)
    {
        var b = new Border { Child = e, HorizontalAlignment = HorizontalAlignment.Center, VerticalAlignment = VerticalAlignment.Center };
        return b;
    }

    private UIElement BuildHeader()
    {
        var items = new List<UIElement?>();
        if (info != null) items.Add(K.Badge(RedisModel.KindLabel(Kind, info.Str("type")), TK.Accent, TK.AccentSoft, 11));
        var name = K.Text(Key, 13, TK.Text, FontWeights.SemiBold, mono: true);
        name.MaxWidth = 460;
        K.Tip(name, Key);
        items.Add(name);
        items.Add(K.IconButton("copy", L.T("explorer.copyName"), CopyName, 14, 24));
        if (info != null)
        {
            items.Add(K.Margin(K.VLine(), 4, 4, 4, 4));
            items.Add(TtlChip());
            if (info.Str("encoding").Length > 0) items.Add(RedisFact.Make(L.T("redis.key.encoding"), info.Str("encoding")));
            if (info.Num("memory") > 0) items.Add(RedisFact.Make(L.T("redis.key.memory"), MonitorFmt.Bytes(info.Num("memory"))));
            items.Add(RedisFact.Make(L.T("redis.key.length"), RedisModel.Int(info.Num("length"))));
        }
        items.Add(K.Spacer());
        if (loading) items.Add(K.Spin(14));
        if (Conn.IsProd) items.Add(K.Badge(L.T("explorer.env.prod"), TK.Danger, TK.DangerSoft));
        if (result != null && !Editable) items.Add(K.Tip(K.Badge(L.T("table.readOnly")), result.ObjOrEmpty("editable").Str("reason")));
        items.Add(K.IconButton("refresh", L.T("common.refresh") + " (F5)", () => Ui.Run(() => Load(keep: true))));
        if (Editable && result != null)
        {
            items.Add(K.IconButton("edit", L.T("redis.key.rename"), Rename));
            items.Add(K.IconButton("trash", L.T("redis.key.delete"), () => Ui.Run(DeleteKey)));
        }
        items.Add(K.IconButton("download", L.T("table.export"), Export));
        if (Editable && Collection) items.Add(K.IconButton("upload", L.T("table.import"), Import));
        items.Add(K.IconButton("terminal", L.T("table.openConsole"), OpenConsole));
        var row = K.Row(6, items);
        row.Margin = new Thickness(10, 4, 8, 4);
        // 生产连接的红框由主窗口的工作区统一画（网页版的 .kv.prod 顶边红线在这里不再重复）
        var box = K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
        box.MinHeight = 38;
        return box;
    }

    /// <summary>TTL：可写时点开改过期时间</summary>
    private FrameworkElement TtlChip()
    {
        var text = RedisModel.TtlText(info?.Long("ttl", -1) ?? -1);
        var content = K.Row(4, K.Icon("clock", 13), K.Text(text, 12, null, mono: true));
        if (!Editable)
        {
            var b = K.Box(content, TK.Bg, 12, TK.Border, new Thickness(8, 2, 9, 2));
            b.SetResourceReference(TextElement.ForegroundProperty, TK.Text2);
            return b;
        }
        var btn = new Btn
        {
            CornerRadius = new CornerRadius(12), Padding = new Thickness(8, 2, 9, 2), BorderThickness = new Thickness(1), Child = content,
            NormalKey = TK.Bg, BorderKey = TK.Border, HoverBorderKey = TK.Accent,
        };
        btn.SetResourceReference(TextElement.ForegroundProperty, TK.Text2);
        btn.Click += SetTtl;
        btn.UpdateLook();
        K.Tip(btn, L.T("redis.key.setTtl"));
        return btn;
    }

    private UIElement BuildSubBar()
    {
        var items = new List<UIElement?>();
        var editable = Editable;
        if (GridEditable)
        {
            items.Add(K.IconButton("row-add", L.T("grid.addRow") + " (Alt+Insert)", () => grid.AddRow()));
            items.Add(K.IconButton("row-remove", L.T("grid.deleteRows") + " (Alt+Delete)", grid.DeleteSelected));
            var undo = K.IconButton("undo", L.T("table.revertAll"), grid.RevertAll);
            undo.IsEnabled = changes > 0;
            items.Add(undo);
            var pv = K.IconButton("code", L.T("table.previewCmd"), () => Ui.Run(() => SubmitGrid(true)));
            pv.IsEnabled = changes > 0 && !submitting;
            items.Add(pv);
            var submit = K.Button(L.T("table.submit") + (changes > 0 ? " " + changes : ""), () => Ui.Run(() => SubmitGrid(false)), "check",
                changes > 0 ? BtnKind.Primary : BtnKind.Secondary, changes > 0 && !submitting);
            K.Tip(submit, L.T("table.submit") + " (Ctrl+S)");
            items.Add(submit);
            if (submitting) items.Add(K.Spin(13));
        }
        if (Kind == "list" && editable)
        {
            items.Add(K.Margin(K.VLine(), 4, 4, 4, 4));
            items.Add(K.ToolButton(L.T("redis.table.pushHead"), "arrow-up", () => Push(true)));
            items.Add(K.ToolButton(L.T("redis.table.pushTail"), "arrow-down", () => Push(false)));
        }
        if (Kind == "stream" && editable)
        {
            items.Add(K.ToolButton(L.T("redis.table.addEntry"), "plus", AddEntry));
            items.Add(K.ToolButton(L.T("redis.table.deleteEntries"), "trash", () => Ui.Run(DeleteEntries)));
        }
        if (SupportsWhere) items.Add(K.Grow(FilterBox()));
        else items.Add(K.Spacer());
        if (SupportsOrder)
        {
            var opts = Kind == "stream"
                ? new[] { ("asc", L.T("redis.table.idAsc")), ("desc", L.T("redis.table.idDesc")) }
                : new[] { ("asc", L.T("redis.table.scoreAsc")), ("desc", L.T("redis.table.scoreDesc")) };
            var seg = new Segmented(opts, sortDir);
            seg.Changed += SetOrder;
            items.Add(seg);
        }
        if (Kind == "stream")
            items.Add(RedisToggle.Make("panel-right", L.T("redis.groups.title"), showGroups, on =>
            {
                showGroups = on;
                groupsPanel.Visibility = on ? Visibility.Visible : Visibility.Collapsed;
            }));
        var row = K.Row(4, items);
        row.Margin = new Thickness(8, 4, 8, 4);
        var box = K.Box(row, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1));
        box.MinHeight = 36;
        return box;
    }

    /// <summary>字段 / 成员模式的过滤框：左边类型标签，右边说明气泡；Enter 过滤</summary>
    private FrameworkElement FilterBox()
    {
        var label = K.Text(Kind == "hash" ? L.T("redis.table.filterField") : L.T("redis.table.filterMember"), 11.5, TK.Text2);
        var lb = K.Box(K.Center(label), TK.BgAlt, 0, TK.Border, new Thickness(8, 0, 8, 0), new Thickness(0, 0, 1, 0));
        var g = new Grid { Height = 28 };
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        g.ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        g.Children.Add(lb);
        Region.Detach(filter);
        filter.VerticalAlignment = VerticalAlignment.Center;
        Grid.SetColumn(filter, 1);
        g.Children.Add(filter);
        var tip = K.Margin(K.Info(L.T("redis.table.filterHelp")), 0, 0, 6, 0);
        Grid.SetColumn(tip, 2);
        g.Children.Add(tip);
        var outer = K.Box(g, TK.Input, 5, TK.BorderStrong);
        outer.ClipToBounds = true;
        outer.Margin = new Thickness(6, 0, 4, 0);
        outer.MinWidth = 160;
        return outer;
    }

    private UIElement BuildStatus()
    {
        var n = RowsCount;
        var range = n == 0 ? "0" : $"{RowOffset + 1}–{RowOffset + n}";
        var items = new List<UIElement?>
        {
            K.Text($"{range}{(result?.Bool("has_more") == true ? "+" : "")} {L.T("table.rows")}", 12, TK.Text2),
        };
        if (result != null) items.Add(K.Text("· " + Fmt.Ms(result.Num("duration_ms")), 12, TK.Text3));
        if (changes > 0) items.Add(K.Text("· " + L.T("table.pending", "n", changes), 12, TK.Warning));
        items.Add(K.Spacer());
        var sizes = new[] { 100, 500, 1000, 5000 }.Select(x => (x.ToString(), x.ToString())).ToList();
        var combo = K.Combo(sizes, limit.ToString(), v =>
        {
            if (!int.TryParse(v, out var x) || x == limit) return;
            if (!ConfirmDiscard())
            {
                status.Invalidate();
                return;
            }
            limit = x;
            Ui.Run(() => Load(force: true));
        }, 70);
        AutomationProperties2.SetName(combo, L.T("redis.table.pageSize"));
        K.Tip(combo, L.T("redis.table.pageSize"));
        items.Add(combo);
        var prev = K.IconButton("chevron-left", L.T("table.prev"), () => Page(-1), 15, 24);
        prev.IsEnabled = CanPrev && !loading;
        var next = K.IconButton("chevron-right", L.T("table.next"), () => Page(1), 15, 24);
        next.IsEnabled = result?.Bool("has_more") == true && !loading;
        items.Add(prev);
        items.Add(next);
        var row = K.Row(6, items);
        row.Margin = new Thickness(12, 0, 6, 0);
        var b = K.Box(row, TK.BgAlt, 0, TK.Border, null, new Thickness(0, 1, 0, 0));
        b.Height = 30;
        return b;
    }

    // ================= 提交 =================

    private bool ProdOk(int n) =>
        !Conn.IsProd || Dialogs.Confirm(L.T("table.prodTitle"), L.T("table.prodHint", "n", n, "name", Conn.Name), L.T("table.submit"), true);

    private void SetSubmitting(bool on)
    {
        submitting = on;
        if (stringEditor != null) stringEditor.Saving = on;
        if (jsonEditor != null) jsonEditor.Saving = on;
        subBar.Invalidate();
    }

    /// <summary>
    /// 提交一组修改（POST /data/apply）；dry 只取将执行的命令并显示预览。成功返回 null（并重新加载当前页），失败返回给用户看的原因
    /// （不在同一事务里且已执行了一部分时同样重新加载）。
    /// </summary>
    private async Task<string?> ApplyAsync(JArr list, bool dry = false, bool reload = true)
    {
        if (offline || list.Count == 0) return null;
        string? err = null;
        List<string>? preview = null;
        var atomic = true;
        SetSubmitting(true);
        try
        {
            var r = await Core.Post(Conn.Server.Id, Api + "/data/apply", Json.O("db", Db, "table", Key, "changes", list, "dry_run", dry));
            atomic = r.Bool("atomic", true);
            var failedAt = r.Int("failed_at", -1);
            if (dry) preview = r.Strs("statements");
            else if (failedAt < 0)
            {
                Toast.Success(L.T("table.applied", "n", r.Int("applied")));
                if (reload) await Load(keep: true, force: true);
            }
            else if (!atomic && r.Int("applied") > 0)
            {
                // 不在同一事务里、前面几处已经生效：重新加载看到真实状态
                err = L.T("table.applyFailedPartial", "n", failedAt + 1, "applied", r.Int("applied"), "err", r.Str("error"));
                await Load(keep: true, force: true);
            }
            else err = L.T(atomic ? "table.applyFailed" : "table.applyFailedNone", "n", failedAt + 1, "err", r.Str("error"));
        }
        catch (Exception e) { err = Errors.Text(e); }
        finally { SetSubmitting(false); }
        // 预览在提交状态结束后再弹（预览里点「提交」要能接着提交）
        if (preview != null) ShowPreview(preview, atomic);
        return err;
    }

    /// <summary>表格的修改：dry 时先看将执行的命令；列表删除带上旧值核对</summary>
    private async Task SubmitGrid(bool dry)
    {
        if (offline || submitting || grid.ChangeCount == 0) return;
        if (!dry && !ProdOk(grid.ChangeCount)) return;
        JArr list;
        try { list = await GridSubmit.Changes(grid, Db, Key); }
        catch (Exception e)
        {
            Toast.Error(e);
            return;
        }
        list = RedisModel.PrepareChanges(Kind, list, grid.Model.Columns, grid.Model.Rows);
        if (await ApplyAsync(list, dry) is { } err) Toast.Error(err);
    }

    private void ShowPreview(List<string> statements, bool atomic)
    {
        var d = new Dialog(L.T("table.previewCmd"), 760, 480, resizable: true);
        var text = string.Join("\n", statements);
        var ed = new SqlEditor(text) { QueryLanguage = Conn.Language, Server = Conn.Server.Id, ConnectionId = Conn.Id };
        ed.Editor.IsReadOnly = true;
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        if (!atomic && statements.Count > 1)
        {
            var note = RedisKit.Note("warning", L.T("table.nonAtomic"), TK.Warning);
            note.Margin = new Thickness(0, 0, 0, 10);
            g.Children.Add(note);
        }
        var box = K.Box(ed, null, 6, TK.Border);
        box.ClipToBounds = true;
        Grid.SetRow(box, 1);
        g.Children.Add(box);
        d.SetBody(g);
        var go = false;
        d.AddButton(L.T("common.copy"), () => { if (Clipboard2.SetText(text)) Toast.Success(L.T("common.copied")); }, BtnKind.Ghost, "copy");
        d.AddButton(L.T("common.close"), d.Cancel);
        d.AddButton(L.T("table.submit"), () =>
        {
            go = true;
            d.Accept();
        }, BtnKind.Primary, "check");
        d.ShowModal();
        if (go) Ui.Run(() => SubmitGrid(false));
    }

    /// <summary>字符串保存：带上原值让服务端核对（值被截断时不带）</summary>
    private async Task SaveString(object value, object? old)
    {
        if (!ProdOk(1)) return;
        var ch = Json.O("op", "update", "key", new JObj(), "set", Json.O("value", value));
        if (old != null) ch["old"] = Json.O("value", old);
        if (await ApplyAsync(RedisModel.One(ch)) is { } err) Toast.Error(err);
    }

    /// <summary>ReJSON 保存：整篇 JSON.SET，带上原文档核对</summary>
    private async Task SaveJson(object? doc, object? old)
    {
        if (!ProdOk(1)) return;
        var ch = Json.O("op", "update", "key", new JObj(), "set", Json.O("json", Json.O("$json", doc)));
        if (old is JObj o && o.Has("$json")) ch["old"] = Json.O("json", old);
        if (await ApplyAsync(RedisModel.One(ch)) is { } err) Toast.Error(err);
    }

    // ================= 键操作 =================

    private void CopyName()
    {
        if (Clipboard2.SetText(Key)) Toast.Success(L.T("common.copied"));
    }

    private void OpenConsole()
    {
        if (offline || MainWindow.Instance == null) return;
        MainWindow.OpenConsole(Conn, Db, "", RedisModel.ReadCommand(Kind, Key));
    }

    private void Export()
    {
        if (!offline) ExportDialog.Open(Conn, Db, Key, "");
    }

    private void Import()
    {
        if (!offline && ImportDialog.Open(Conn, Db, Key, "")) Ui.Run(() => Load(force: true));
    }

    /// <summary>键改名、删除后刷新对象树里这个库（不知道键在哪个文件夹里，刷新整个库已展开的层）</summary>
    private void RefreshTree() => MainWindow.Instance?.Explorer.ReloadConnection(Conn.Server.Id, Conn.Id, Db);

    /// <summary>
    /// 一个小表单对话框：主按钮与 Submit（单行输入框按 Enter）共用一个提交；执行中按钮不可点、不能关闭，错误显示在底部。
    /// canOk 决定主按钮能不能点（输入变了调 Revalidate）；extra 是主按钮左边的另一个动作（例如「永不过期」）。
    /// </summary>
    private static RedisDialog FormDialog(string title, double width, UIElement content, string okText, Func<RedisDialog, Task> ok, Func<bool>? canOk = null, string okIcon = "check",
        (string Text, string Icon, Func<RedisDialog, Task> Run)? extra = null)
    {
        var d = new RedisDialog(title, width);
        d.SetBody(content);
        var buttons = new List<Btn>();
        Btn? okBtn = null;
        void Sync()
        {
            foreach (var b in buttons) b.IsEnabled = !d.Busy;
            if (okBtn != null) okBtn.IsEnabled = !d.Busy && (canOk?.Invoke() ?? true);
        }
        async Task Go(Func<RedisDialog, Task> run)
        {
            if (d.Busy) return;
            d.Busy = true;
            d.ClearError();
            Sync();
            try { await run(d); }
            finally
            {
                d.Busy = false;
                Sync();
            }
        }
        if (extra is { } x) buttons.Add(d.AddButton(x.Text, () => Ui.Run(() => Go(x.Run)), BtnKind.Ghost, x.Icon));
        d.AddButton(L.T("common.cancel"), d.Cancel);
        okBtn = d.AddButton(okText, () => Ui.Run(() => Go(ok)), BtnKind.Primary, okIcon);
        d.Submit = () =>
        {
            if (!d.Busy && (canOk?.Invoke() ?? true)) Ui.Run(() => Go(ok));
        };
        d.Revalidate = Sync;
        Sync();
        return d;
    }

    private void SetTtl()
    {
        if (offline || info == null) return;
        var ttl = info.Long("ttl", -1);
        var field = new Field(ttl > 0 ? ttl.ToString() : "", "", mono: true);
        async Task Apply(RedisDialog d, double sec)
        {
            if (double.IsNaN(sec) || double.IsInfinity(sec) || sec == 0 || sec < 0 && sec != -1)
            {
                d.ShowError(L.T("redis.key.badTtl"));
                return;
            }
            var ch = sec < 0 ? Json.O("op", "persist") : Json.O("op", "expire", "args", Json.O("ttl", (long)Math.Floor(sec)));
            if (await ApplyAsync(RedisModel.One(ch)) is { } err) d.ShowError(err);
            else d.Accept();
        }
        static double Parse(string s) => double.TryParse(s.Trim(), System.Globalization.NumberStyles.Float, System.Globalization.CultureInfo.InvariantCulture, out var v) ? v : double.NaN;
        var d = FormDialog(L.T("redis.key.setTtl"), 400, RedisKit.Labeled(L.T("redis.key.ttlSeconds"), field), L.T("common.apply"),
            dd => Apply(dd, Parse(field.Text)), () => field.Text.Trim().Length > 0, "check",
            (L.T("redis.key.persist"), "clock", dd => Apply(dd, -1)));
        field.Changed += _ => d.Revalidate();
        field.Submitted += () => d.Submit();
        d.Loaded += (_, _) => field.FocusInput();
        d.ShowModal();
    }

    private void Rename()
    {
        if (offline) return;
        var old = Key;
        var field = new Field(old, "", mono: true);
        async Task Go(RedisDialog d)
        {
            var name = field.Text;
            if (name.Length == 0 || name == old) return;
            if (!ProdOk(1)) return;
            if (await ApplyAsync(RedisModel.One(Json.O("op", "rename", "args", Json.O("new_name", name))), reload: false) is { } err)
            {
                d.ShowError(err);
                return;
            }
            d.Accept();
            // 标签跟着改名：视图里的键名、标题、去重用的 key（以「:键名」结尾时替换）
            ctx.Table = name;
            if (ctx.Tab != null)
            {
                ctx.Tab.SetTitle(name);
                if (ctx.Tab.Key.EndsWith(":" + old, StringComparison.Ordinal)) ctx.Tab.Key = ctx.Tab.Key.Substring(0, ctx.Tab.Key.Length - old.Length) + name;
                Workbench.Current?.Persist();
            }
            RefreshTree();
            await Load(force: true);
        }
        var d = FormDialog(L.T("redis.key.renameTitle"), 480, RedisKit.Labeled(L.T("redis.key.newName"), field), L.T("redis.key.rename"), Go,
            () => field.Text.Length > 0 && field.Text != old, "edit");
        field.Changed += _ => d.Revalidate();
        field.Submitted += () => d.Submit();
        d.Loaded += (_, _) => field.FocusInput();
        d.ShowModal();
    }

    private async Task DeleteKey()
    {
        if (offline) return;
        var key = Key;
        if (!RedisKit.TypeToConfirm(L.T("redis.key.deleteTitle", "name", key), L.T("redis.key.deleteHint"), L.T("redis.key.typeToConfirm"), key, L.T("redis.key.delete"))) return;
        if (!RedisKit.ProdOk(Conn)) return;
        try
        {
            var r = await Core.Post(Conn.Server.Id, Api + "/actions", Json.O("action", "drop", "db", Db, "table", key, "execute", true));
            if (r.Int("failed_at", -1) >= 0)
            {
                Toast.Error(r.Str("error") is { Length: > 0 } e ? e : L.T("redis.key.deleteFailed"));
                return;
            }
            Toast.Success(L.T("redis.key.deleted", "name", key));
            RefreshTree();
            changes = 0;
            editorDirty = false;
            UpdateDirty();
            if (ctx.Tab != null) Workbench.Current?.Close(ctx.Tab, true);
            else
            {
                gone = true;
                result = null;
                Render();
            }
        }
        catch (Exception e) { Toast.Error(e); }
    }

    /// <summary>列表插入首尾（LPUSH / RPUSH）</summary>
    private void Push(bool head)
    {
        if (offline) return;
        var field = new Field("", "", mono: true, multiline: true) { Height = 110 };
        var d = FormDialog(head ? L.T("redis.table.pushHead") : L.T("redis.table.pushTail"), 500, RedisKit.Labeled(L.T("redis.table.element"), field), L.T("common.confirm"),
            async dd =>
            {
                if (await ApplyAsync(RedisModel.One(Json.O("op", head ? "lpush" : "rpush", "args", Json.O("value", field.Text)))) is { } err) dd.ShowError(err);
                else dd.Accept();
            }, null, head ? "arrow-up" : "arrow-down");
        d.Loaded += (_, _) => field.FocusInput();
        d.ShowModal();
    }

    /// <summary>Stream 添加条目（XADD，ID 空为自动生成）</summary>
    private void AddEntry()
    {
        if (offline) return;
        var id = new Field("*", L.T("redis.table.entryIdPh"), mono: true);
        var pairs = new RedisPairsEditor(L.T("redis.table.field"), L.T("redis.table.value"), L.T("redis.table.addField"));
        var content = K.Col(14, RedisKit.Labeled(L.T("redis.table.entryId"), id), pairs);
        var d = FormDialog(L.T("redis.table.addEntry"), 580, content, L.T("redis.table.addEntry"), async dd =>
        {
            var fields = new JObj();
            foreach (var (a, b) in pairs.Pairs)
            {
                if (a.Length == 0 && b.Length == 0) continue;
                if (a.Length == 0)
                {
                    dd.ShowError(L.T("redis.newKey.needField"));
                    return;
                }
                fields[a] = b;
            }
            if (fields.Count == 0)
            {
                dd.ShowError(L.T("redis.newKey.needValue"));
                return;
            }
            var ch = Json.O("op", "xadd", "args", Json.O("id", id.Text.Trim().Length > 0 ? id.Text.Trim() : "*", "fields", fields));
            if (await ApplyAsync(RedisModel.One(ch)) is { } err) dd.ShowError(err);
            else dd.Accept();
        }, null, "plus");
        d.ShowModal();
    }

    /// <summary>删除选中的 Stream 条目（XDEL）</summary>
    private async Task DeleteEntries()
    {
        if (offline) return;
        var idc = RedisModel.IndexOf(grid.Model.Columns, "id");
        if (idc < 0) return;
        var ids = grid.SelectedRows().Select(r => grid.Model.Value(r, idc)).OfType<string>().Distinct().ToList();
        if (ids.Count == 0) return;
        var msg = string.Join("\n", ids.Take(5)) + (ids.Count > 5 ? "\n…" : "");
        if (!Dialogs.Confirm(L.T("redis.table.deleteEntriesTitle", "n", ids.Count), msg, L.T("common.delete"), true)) return;
        if (!ProdOk(ids.Count)) return;
        if (await ApplyAsync(new JArr(ids.Select(x => (object?)Json.O("op", "xdel", "args", Json.O("id", x))))) is { } err) Toast.Error(err);
    }

    private void CreateGroup()
    {
        if (offline) return;
        var name = new Field("", "", mono: true);
        var start = new Field("$", "", mono: true);
        var content = K.Col(12, RedisKit.Labeled(L.T("redis.groups.name"), name), RedisKit.Labeled(L.T("redis.groups.startId"), start, L.T("redis.groups.startIdHelp")));
        var d = FormDialog(L.T("redis.groups.create"), 440, content, L.T("redis.groups.create"), async dd =>
        {
            if (name.Text.Trim().Length == 0) return;
            var ch = Json.O("op", "xgroup_create", "args", Json.O("group", name.Text.Trim(), "id", start.Text.Trim().Length > 0 ? start.Text.Trim() : "$"));
            if (await ApplyAsync(RedisModel.One(ch)) is { } err) dd.ShowError(err);
            else dd.Accept();
        }, () => name.Text.Trim().Length > 0, "plus");
        name.Changed += _ => d.Revalidate();
        name.Submitted += () => d.Submit();
        start.Submitted += () => d.Submit();
        d.Loaded += (_, _) => name.FocusInput();
        d.ShowModal();
    }

    private async Task DestroyGroup(string name)
    {
        if (offline) return;
        if (!Dialogs.Confirm(L.T("redis.groups.destroyTitle", "name", name), L.T("redis.groups.destroyHint"), L.T("common.delete"), true)) return;
        if (!ProdOk(1)) return;
        if (await ApplyAsync(RedisModel.One(Json.O("op", "xgroup_destroy", "args", Json.O("group", name)))) is { } err) Toast.Error(err);
    }

    // ================= 键盘 =================

    private void OnKey(object sender, KeyEventArgs e)
    {
        if (RedisKeys.Plain(e, System.Windows.Input.Key.F5))
        {
            e.Handled = true;
            Ui.Run(() => Load(keep: true));
        }
        else if (RedisKeys.Ctrl(e, System.Windows.Input.Key.S))
        {
            e.Handled = true;
            switch (Kind)
            {
                case "string": stringEditor?.Save(); break;
                case "json": jsonEditor?.Save(); break;
                default:
                    if (changes > 0) Ui.Run(() => SubmitGrid(false));
                    break;
            }
        }
    }
}
