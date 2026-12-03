using System.Globalization;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Controls.Primitives;
using System.Windows.Input;
using System.Windows.Media;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 数据表格（spec §9.1，对标 DataGrip）：自绘、行列双向虚拟化（只画看得见的格子，10 万行照样流畅）。
/// 单击 / 拖动 / Shift 框选、Ctrl 多选、键盘移动、直接打字或 F2 / 双击 / 回车编辑、Esc、复制多种格式（grid.copy）、
/// 从 Excel 粘贴（grid.parse_paste，超出时追加新行）、Delete 置空、置 NULL / 默认值、撤销、改动着色、行号栏状态、
/// 拖动列宽、表头排序、隐藏 / 冻结列、转置（单行竖排）、右键菜单、外键跳转（由所在标签页提供菜单项）。
/// 非关系库的结果（DataModel 不是 relational，docs/drivers.md §4）：$json / $ext / $none 的显示与编辑（特殊类型只改值、类型不变），
/// 「删除字段」代替「置为默认值」，复制只有 TSV / CSV / JSON（还原成文档）/ Markdown，按此值筛选生成过滤器 JSON 或 query string。
/// </summary>
internal sealed class DataGridView : Grid
{
    public readonly GridModel Model = new();
    private readonly Surface surface;
    private readonly ScrollBar vbar = new() { Orientation = Orientation.Vertical };
    private readonly ScrollBar hbar = new() { Orientation = Orientation.Horizontal };
    private readonly Canvas overlay = new() { ClipToBounds = true };

    // ---------- 选项（所在页面设置） ----------
    public string QueryLanguage = "sql:mysql";
    /// <summary>数据模型：relational（默认）/ document / search / keyvalue；在 SetData 之前设置</summary>
    public string DataModel
    {
        get => Model.DataModel;
        set => Model.DataModel = string.IsNullOrEmpty(value) ? "relational" : value;
    }
    public int RowOffset;
    public string? SortColumn;
    public string SortDir = "";
    public Func<int, int, Task<object?>>? LoadFull;
    public Action<string>? FilterRequested;
    public Action<string, string>? SortRequested;
    public Action? SubmitRequested;
    /// <summary>所在页面追加的右键菜单项（外键跳转等）：参数为数据行号、列号</summary>
    public Func<int, int, IEnumerable<MenuSpec?>>? ExtraMenu;
    public event Action? SelectionChanged;
    public event Action<int>? ChangesChanged;

    // ---------- 视图状态 ----------
    private readonly List<int> vis = new();
    private bool transposed;
    private int record;
    private int frozen;
    private double scrollX, scrollY;
    private (int R, int C) anchor, focus;
    private readonly List<(int R0, int C0, int R1, int C1)> extraRanges = new();
    private string nullText = "NULL";

    private double RowH => Settings.RowHeight;
    private double HeadH => RowH + 3;
    private double FontSize => Settings.GridFontSize;
    private const double Pad = 6;

    public DataGridView()
    {
        ColumnDefinitions.Add(new ColumnDefinition { Width = new GridLength(1, GridUnitType.Star) });
        ColumnDefinitions.Add(new ColumnDefinition { Width = GridLength.Auto });
        RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        surface = new Surface(this);
        Children.Add(surface);
        Children.Add(overlay);
        Grid.SetColumn(vbar, 1);
        Children.Add(vbar);
        Grid.SetRow(hbar, 1);
        Children.Add(hbar);
        vbar.Scroll += (_, _) => { scrollY = vbar.Value; Redraw(); };
        vbar.ValueChanged += (_, _) => { if (Math.Abs(scrollY - vbar.Value) > 0.5) { scrollY = vbar.Value; Redraw(); } };
        hbar.Scroll += (_, _) => { scrollX = hbar.Value; Redraw(); };
        hbar.ValueChanged += (_, _) => { if (Math.Abs(scrollX - hbar.Value) > 0.5) { scrollX = hbar.Value; Redraw(); } };
        SizeChanged += (_, _) => UpdateScrollBars();
        Model.Changed += () =>
        {
            ChangesChanged?.Invoke(Model.ChangeCount);
            UpdateScrollBars();
            Redraw();
        };
        Theme.Changed.Watch(this, Redraw);
        Settings.Changed.Watch(this, () => { nullText = Settings.NullText; UpdateScrollBars(); Redraw(); });
        nullText = Settings.NullText;
        SetResourceReference(BackgroundProperty, TK.Bg);
        AutomationProperties2.SetName(this, "grid");
    }

    // ================= 数据 =================

    public void SetData(List<GridColumn> cols, List<object?[]> rows, bool editable, List<string>? keyCols = null, string table = "", string db = "")
    {
        CancelEdit();
        Model.Editable = editable;
        Model.KeyCols = keyCols ?? new List<string>();
        Model.Table = table;
        Model.Db = db;
        AutoWidths(cols, rows);
        Model.Reset(cols, rows);
        vis.Clear();
        for (var i = 0; i < cols.Count; i++) if (!cols[i].Hidden) vis.Add(i);
        frozen = Math.Min(frozen, vis.Count);
        anchor = focus = (0, 0);
        extraRanges.Clear();
        record = 0;
        scrollY = 0;
        vbar.Value = 0;
        UpdateScrollBars();
        Redraw();
    }

    public void AppendRows(IEnumerable<object?[]> rows)
    {
        Model.Append(rows);
    }

    public int ChangeCount => Model.ChangeCount;

    private void AutoWidths(List<GridColumn> cols, List<object?[]> rows)
    {
        var gt = GlyphText.Get(Theme.UiFont, FontSize);
        var gb = GlyphText.Get(Theme.UiFont, FontSize, bold: true);
        for (var c = 0; c < cols.Count; c++)
        {
            if (cols[c].Width > 0) continue;
            var w = gb.Width(cols[c].Name) + 18 + (cols[c].Pk ? 14 : 0);
            var n = Math.Min(rows.Count, 60);
            for (var r = 0; r < n; r++)
            {
                if (c >= rows[r].Length) continue;
                var text = GridModel.Display(rows[r][c], nullText);
                if (text.Length > 60) text = text.Substring(0, 60);
                w = Math.Max(w, gt.Width(text));
            }
            cols[c].Width = Math.Round(Math.Max(64, Math.Min(380, w + Pad * 2 + 4)));
        }
    }

    public bool Transposed
    {
        get => transposed;
        set
        {
            if (transposed == value) return;
            CancelEdit();
            transposed = value;
            record = Math.Max(0, Math.Min(focus.R, Model.RowCount - 1));
            anchor = focus = (0, 0);
            extraRanges.Clear();
            scrollX = scrollY = 0;
            hbar.Value = vbar.Value = 0;
            UpdateScrollBars();
            Redraw();
        }
    }

    public void ToggleTranspose()
    {
        if (!transposed) record = DataRow(focus.R, focus.C);
        Transposed = !transposed;
    }

    // ================= 坐标映射 =================

    private int VisRows => transposed ? vis.Count : Model.RowCount;
    private int VisCols => transposed ? (Model.RowCount > 0 ? 1 : 0) : vis.Count;
    private int DataRow(int vr, int vc) => transposed ? record : vr;
    private int DataCol(int vr, int vc) => transposed ? (vr >= 0 && vr < vis.Count ? vis[vr] : -1) : (vc >= 0 && vc < vis.Count ? vis[vc] : -1);

    private double ColWidth(int vc)
    {
        if (transposed) return Math.Max(320, surface.ActualWidth - GutterW - 2);
        return vc >= 0 && vc < vis.Count ? Model.Columns[vis[vc]].Width : 0;
    }

    private double GutterW
    {
        get
        {
            if (transposed)
            {
                var gb = GlyphText.Get(Theme.UiFont, FontSize, bold: true);
                var w = vis.Count == 0 ? 80 : vis.Max(i => gb.Width(Model.Columns[i].Name));
                return Math.Round(Math.Max(110, Math.Min(260, w + 30)));
            }
            var digits = (Model.RowCount + RowOffset).ToString(CultureInfo.InvariantCulture).Length;
            return Math.Max(42, digits * 7.5 + 24);
        }
    }

    private int FrozenVis => transposed ? 0 : Math.Min(frozen, vis.Count);

    private double FrozenWidth
    {
        get
        {
            double w = 0;
            for (var i = 0; i < FrozenVis; i++) w += ColWidth(i);
            return w;
        }
    }

    private double TotalWidth
    {
        get
        {
            double w = 0;
            for (var i = 0; i < VisCols; i++) w += ColWidth(i);
            return w;
        }
    }

    /// <summary>可见列在屏幕上的左边与宽度（冻结列不随横向滚动）</summary>
    private double ColX(int vc)
    {
        double x = GutterW;
        for (var i = 0; i < vc; i++) x += ColWidth(i);
        return vc < FrozenVis ? x : x - scrollX;
    }

    private double RowY(int vr) => HeadH + vr * RowH - scrollY;

    // ================= 滚动 =================

    private void UpdateScrollBars()
    {
        var viewH = Math.Max(0, surface.ActualHeight - HeadH);
        var totalH = VisRows * RowH;
        vbar.ViewportSize = Math.Max(1, viewH);
        vbar.Maximum = Math.Max(0, totalH - viewH + 2);
        vbar.LargeChange = Math.Max(RowH, viewH - RowH);
        vbar.SmallChange = RowH;
        vbar.Visibility = totalH > viewH + 1 ? Visibility.Visible : Visibility.Collapsed;
        scrollY = Math.Max(0, Math.Min(scrollY, vbar.Maximum));
        vbar.Value = scrollY;

        var viewW = Math.Max(0, surface.ActualWidth - GutterW - FrozenWidth);
        var scrollable = TotalWidth - FrozenWidth;
        hbar.ViewportSize = Math.Max(1, viewW);
        hbar.Maximum = Math.Max(0, scrollable - viewW + 2);
        hbar.LargeChange = Math.Max(40, viewW - 40);
        hbar.SmallChange = 40;
        hbar.Visibility = scrollable > viewW + 1 ? Visibility.Visible : Visibility.Collapsed;
        scrollX = Math.Max(0, Math.Min(scrollX, hbar.Maximum));
        hbar.Value = scrollX;
    }

    private void SetScroll(double x, double y)
    {
        scrollX = Math.Max(0, Math.Min(x, hbar.Maximum));
        scrollY = Math.Max(0, Math.Min(y, vbar.Maximum));
        hbar.Value = scrollX;
        vbar.Value = scrollY;
        PositionEditor();
        Redraw();
    }

    private void ScrollIntoView(int vr, int vc)
    {
        var viewH = surface.ActualHeight - HeadH;
        var y = scrollY;
        var top = vr * RowH;
        if (top < y) y = top;
        else if (top + RowH > y + viewH) y = top + RowH - viewH;
        var x = scrollX;
        if (vc >= FrozenVis && vc < VisCols)
        {
            double left = 0;
            for (var i = FrozenVis; i < vc; i++) left += ColWidth(i);
            var viewW = surface.ActualWidth - GutterW - FrozenWidth;
            var w = ColWidth(vc);
            if (left < x) x = left;
            else if (left + w > x + viewW) x = Math.Min(left, left + w - viewW);
        }
        SetScroll(x, y);
    }

    public void ScrollToRow(int dataRow)
    {
        if (transposed) Transposed = false;
        if (dataRow < 0 || dataRow >= Model.RowCount) return;
        anchor = focus = (dataRow, Math.Max(0, focus.C));
        extraRanges.Clear();
        Ui.Post(() => ScrollIntoView(dataRow, focus.C), System.Windows.Threading.DispatcherPriority.Loaded);
        Redraw();
        SelectionChanged?.Invoke();
    }

    private void Redraw() => surface.InvalidateVisual();

    // ================= 选择 =================

    private (int R0, int C0, int R1, int C1) Main => (Math.Min(anchor.R, focus.R), Math.Min(anchor.C, focus.C), Math.Max(anchor.R, focus.R), Math.Max(anchor.C, focus.C));

    private IEnumerable<(int R0, int C0, int R1, int C1)> Ranges
    {
        get
        {
            foreach (var r in extraRanges) yield return r;
            yield return Main;
        }
    }

    private bool InSel(int vr, int vc)
    {
        foreach (var r in Ranges)
            if (vr >= r.R0 && vr <= r.R1 && vc >= r.C0 && vc <= r.C1) return true;
        return false;
    }

    private bool RowFullySelected(int vr)
    {
        foreach (var r in Ranges)
            if (vr >= r.R0 && vr <= r.R1 && r.C0 == 0 && r.C1 == VisCols - 1) return true;
        return false;
    }

    /// <summary>选中的单元格（数据坐标，按行、列排序去重）</summary>
    public List<(int R, int C)> SelectedCells()
    {
        var set = new HashSet<(int, int)>();
        foreach (var rg in Ranges)
            for (var r = Math.Max(0, rg.R0); r <= rg.R1 && r < VisRows; r++)
                for (var c = Math.Max(0, rg.C0); c <= rg.C1 && c < VisCols; c++)
                {
                    var dr = DataRow(r, c);
                    var dc = DataCol(r, c);
                    if (dr >= 0 && dc >= 0) set.Add((dr, dc));
                }
        return set.OrderBy(x => x.Item1).ThenBy(x => x.Item2).ToList();
    }

    public List<int> SelectedRows() => SelectedCells().Select(x => x.R).Distinct().OrderBy(x => x).ToList();

    public (int R, int C) FocusCell => (DataRow(focus.R, focus.C), DataCol(focus.R, focus.C));

    private void Select(int vr, int vc, bool extend, bool add)
    {
        vr = Math.Max(0, Math.Min(vr, VisRows - 1));
        vc = Math.Max(0, Math.Min(vc, VisCols - 1));
        if (add) extraRanges.Add(Main);
        else if (!extend) extraRanges.Clear();
        focus = (vr, vc);
        if (!extend) anchor = focus;
        Redraw();
        SelectionChanged?.Invoke();
    }

    public void SelectAll()
    {
        if (VisRows == 0 || VisCols == 0) return;
        extraRanges.Clear();
        anchor = (0, 0);
        focus = (VisRows - 1, VisCols - 1);
        Redraw();
        SelectionChanged?.Invoke();
    }

    private void SelectRow(int vr, bool extend, bool add)
    {
        if (add) extraRanges.Add(Main);
        else if (!extend) extraRanges.Clear();
        if (!extend) anchor = (vr, 0);
        else anchor = (anchor.R, 0);
        focus = (vr, Math.Max(0, VisCols - 1));
        Redraw();
        SelectionChanged?.Invoke();
    }

    private void SelectColumn(int vc, bool extend, bool add)
    {
        if (VisRows == 0) return;
        if (add) extraRanges.Add(Main);
        else if (!extend) extraRanges.Clear();
        if (!extend) anchor = (0, vc);
        else anchor = (0, anchor.C);
        focus = (VisRows - 1, vc);
        Redraw();
        SelectionChanged?.Invoke();
    }

    /// <summary>工作区工具读选区：行号（显示序号，从 1 开始含翻页偏移）、列名、单元格纯文本</summary>
    public JObj SelectionJson(int maxRows = 100)
    {
        var cells = SelectedCells();
        var rows = cells.Select(x => x.R).Distinct().OrderBy(x => x).Take(maxRows).ToList();
        var cols = cells.Select(x => x.C).Distinct().OrderBy(x => x).ToList();
        var cellArr = new JArr();
        foreach (var (r, c) in cells.Where(x => rows.Contains(x.R)))
            cellArr.Add(Json.A(r + 1 + RowOffset, Model.Columns[c].Name, GridModel.Plain(Model.Value(r, c), "NULL", 500)));
        return Json.O("rows", Json.A(rows.Select(r => (object?)(double)(r + 1 + RowOffset))), "columns", Json.A(cols.Select(c => (object?)Model.Columns[c].Name)), "cells", cellArr,
            "truncated", cells.Select(x => x.R).Distinct().Count() > maxRows ? true : null);
    }

    // ================= 编辑 =================

    private TextBox? editor;
    private ComboBox? enumEditor;
    private (int R, int C) editAt;
    private bool committing;

    public bool IsEditing => editor != null || enumEditor != null;

    public void StartEdit(string? initial = null)
    {
        if (VisRows == 0 || VisCols == 0) return;
        var r = DataRow(focus.R, focus.C);
        var c = DataCol(focus.R, focus.C);
        if (!Model.CanEdit(r, c)) return;
        var col = Model.Columns[c];
        var v = Model.Value(r, c);
        var docMode = Model.DocMode;
        var longText = v is string s && (s.IndexOf('\n') >= 0 || s.Length > 200);
        // 文档类结果：特殊类型、$json 标量、没有的字段在格子里直接改；对象 / 数组、二进制、截断的值进值面板
        var special = docMode
            ? v is JObj o && (o.Has("$trunc") || o.Has("$bin") || o.Has("$hex") || o.Has("$json") && o["$json"] is JObj or JArr)
            : v is JObj o2 && !o2.Has("$default");
        if (initial == null && (longText || special || col.Kind is "json" or "binary" or "geometry"))
        {
            OpenValuePanel(r, c);
            return;
        }
        if (col.Kind is "binary" or "geometry" && initial != null)
        {
            OpenValuePanel(r, c);
            return;
        }
        CancelEdit();
        editAt = (r, c);
        if (col.EnumValues is { Count: > 0 } && initial == null)
        {
            var cb = new ComboBox { IsEditable = false, FontSize = FontSize, MinHeight = 0 };
            foreach (var ev in col.EnumValues) cb.Items.Add(new ComboBoxItem { Content = ev, Tag = ev });
            cb.SelectedItem = cb.Items.Cast<ComboBoxItem>().FirstOrDefault(x => (string)x.Tag == (v as string));
            cb.SelectionChanged += (_, _) => { if (cb.IsDropDownOpen || cb.IsKeyboardFocusWithin) CommitEdit(0, 0); };
            cb.DropDownClosed += (_, _) => CommitEdit(0, 0);
            enumEditor = cb;
            overlay.Children.Add(cb);
            PositionEditor();
            cb.Focus();
            cb.IsDropDownOpen = true;
            return;
        }
        var tb = new TextBox
        {
            Text = initial ?? (docMode ? DocCells.EditText(v) : v is string str ? str : ""),
            FontSize = FontSize, Padding = new Thickness(Pad - 2, 0, Pad - 2, 0), MinHeight = 0, BorderThickness = new Thickness(1.5),
            VerticalContentAlignment = VerticalAlignment.Center,
            TextAlignment = col.Numeric || DocCells.IsNumeric(v) ? TextAlignment.Right : TextAlignment.Left,
        };
        tb.SetResourceReference(TextBox.BorderBrushProperty, TK.Accent);
        tb.PreviewKeyDown += OnEditorKey;
        tb.LostKeyboardFocus += (_, e) =>
        {
            if (e.NewFocus is DependencyObject d && IsDescendant(d)) return;
            CommitEdit(0, 0);
        };
        editor = tb;
        overlay.Children.Add(tb);
        PositionEditor();
        tb.Focus();
        Keyboard.Focus(tb);
        if (initial == null) tb.SelectAll();
        else tb.CaretIndex = tb.Text.Length;
    }

    private bool IsDescendant(DependencyObject d)
    {
        while (d != null)
        {
            if (d == overlay) return true;
            d = VisualTreeHelper.GetParent(d) ?? LogicalTreeHelper.GetParent(d);
        }
        return false;
    }

    private void PositionEditor()
    {
        FrameworkElement? e = editor ?? (FrameworkElement?)enumEditor;
        if (e == null) return;
        var (vr, vc) = VisualOf(editAt.R, editAt.C);
        if (vr < 0)
        {
            e.Visibility = Visibility.Hidden;
            return;
        }
        e.Visibility = Visibility.Visible;
        var x = ColX(vc);
        var y = RowY(vr);
        Canvas.SetLeft(e, x);
        Canvas.SetTop(e, y);
        e.Width = Math.Max(ColWidth(vc) + 1, 140);
        e.Height = RowH + 1;
    }

    private (int R, int C) VisualOf(int r, int c)
    {
        if (transposed) return r == record ? (vis.IndexOf(c), 0) : (-1, -1);
        var vc = vis.IndexOf(c);
        return vc < 0 ? (-1, -1) : (r, vc);
    }

    private void OnEditorKey(object sender, KeyEventArgs e)
    {
        var shift = Keyboard.Modifiers.HasFlag(ModifierKeys.Shift);
        switch (e.Key)
        {
            case Key.Enter when Keyboard.Modifiers.HasFlag(ModifierKeys.Control):
                e.Handled = true;
                CommitEdit(0, 0);
                SubmitRequested?.Invoke();
                break;
            case Key.Enter:
                e.Handled = true;
                CommitEdit(shift ? -1 : 1, 0);
                break;
            case Key.Tab:
                e.Handled = true;
                CommitEdit(0, shift ? -1 : 1);
                break;
            case Key.Escape:
                e.Handled = true;
                CancelEdit();
                surface.Focus();
                break;
        }
    }

    /// <summary>结束编辑并写入；dr/dc 为写入后焦点移动的方向</summary>
    private async void CommitEdit(int dr, int dc)
    {
        if (committing) return;
        var (r, c) = editAt;
        string text;
        if (editor != null) text = editor.Text;
        else if (enumEditor != null) text = (enumEditor.SelectedItem as ComboBoxItem)?.Tag as string ?? "";
        else return;
        var col = Model.Columns[c];
        var cur = Model.Value(r, c);
        bool changed, viaCore;
        if (Model.DocMode && enumEditor == null)
        {
            // 文档：特殊类型只改值、类型不变（核心按类型校验并规范化），$json 按 JSON 解析；没有的字段输入文字即新增该字段
            changed = text != DocCells.EditText(cur);
            viaCore = DocCells.IsExt(cur) || DocCells.IsJson(cur);
        }
        else
        {
            var was = cur == null || cur is JObj o && o.Has("$default") ? null : cur as string;
            changed = text != was && !(was == null && text.Length == 0 && enumEditor == null);
            // 需要转换的类型（JSON 校验、十六进制 → 二进制、扩展类型）交给核心；其余以文字提交，由服务端按列类型转换（spec §9.2）
            viaCore = col.Kind is "json" or "binary" or "bit" or "geometry" || cur is JObj { } jo && !jo.Has("$default");
        }
        if (changed)
        {
            object? value = text;
            if (viaCore)
            {
                committing = true;
                try
                {
                    var pv = await Core.Obj("grid.parse_value", Json.O("text", text, "kind", col.Kind, "nullable", col.Nullable, "orig", cur is JObj ? cur : null));
                    value = pv["value"];
                }
                catch (Exception ex)
                {
                    committing = false;
                    if (editor != null)
                    {
                        K.Tip(editor, Errors.Text(ex));
                        editor.SetResourceReference(TextBox.BorderBrushProperty, TK.Danger);
                        if (editor.ToolTip is ToolTip tt) tt.IsOpen = true;
                    }
                    Toast.Error(Errors.Text(ex));
                    return;
                }
                committing = false;
            }
            Model.SetValue(r, c, value);
        }
        CloseEditor();
        if (dr != 0 || dc != 0)
        {
            var (vr, vc) = VisualOf(r, c);
            if (vr >= 0) Select(vr + dr, vc + dc, false, false);
            ScrollIntoView(focus.R, focus.C);
        }
        surface.Focus();
    }

    public void CancelEdit() => CloseEditor();

    private void CloseEditor()
    {
        if (editor != null)
        {
            overlay.Children.Remove(editor);
            editor = null;
        }
        if (enumEditor != null)
        {
            overlay.Children.Remove(enumEditor);
            enumEditor = null;
        }
    }

    /// <summary>值面板：长文本、JSON、二进制（十六进制 / 图片）、日期</summary>
    public void OpenValuePanel(int r, int c)
    {
        var col = Model.Columns[c];
        var editable = Model.CanEdit(r, c);
        var loader = LoadFull == null || r >= Model.OrigCount ? null : new Func<Task<object?>>(() => LoadFull(r, c));
        var p = new ValuePanel(col, Model.Value(r, c), editable, loader, Model.DocMode);
        if (p.ShowModal() && p.Result is { } res && editable) Model.SetValue(r, c, res.Value);
        surface.Focus();
    }

    // ================= 改值 =================

    public void SetNull()
    {
        Model.Batch(() =>
        {
            foreach (var (r, c) in SelectedCells())
            {
                if (!Model.CanEdit(r, c)) continue;
                Model.SetValue(r, c, Model.Columns[c].Nullable ? null : "");
            }
        });
    }

    public void SetDefault()
    {
        if (Model.DocMode) return;
        Model.Batch(() =>
        {
            foreach (var (r, c) in SelectedCells()) if (Model.CanEdit(r, c)) Model.SetValue(r, c, Json.O("$default", true));
        });
    }

    /// <summary>文档：删除字段（提交为 {"$none": true}）</summary>
    public void DeleteField()
    {
        if (!Model.DocMode) return;
        Model.Batch(() =>
        {
            foreach (var (r, c) in SelectedCells()) if (Model.CanEdit(r, c)) Model.SetValue(r, c, Json.O("$none", true));
        });
    }

    public void RevertSelected()
    {
        Model.Batch(() =>
        {
            foreach (var (r, c) in SelectedCells()) Model.RevertCell(r, c);
        });
    }

    public void AddRow(int? copyFrom = null)
    {
        if (!Model.Editable) return;
        if (transposed) Transposed = false;
        var r = Model.AddRow(copyFrom);
        anchor = focus = (r, 0);
        extraRanges.Clear();
        Ui.Post(() => ScrollIntoView(r, 0), System.Windows.Threading.DispatcherPriority.Loaded);
        surface.Focus();
    }

    public void DeleteSelected()
    {
        if (!Model.Editable) return;
        Model.ToggleDelete(SelectedRows());
    }

    public void Undo()
    {
        if (Model.Undo() is { } at)
        {
            var (vr, vc) = VisualOf(at.R, Math.Max(0, at.C));
            if (vr >= 0)
            {
                Select(vr, Math.Max(0, vc), false, false);
                ScrollIntoView(vr, Math.Max(0, vc));
            }
        }
    }

    public void RevertAll() => Model.RevertAll();

    // ================= 复制粘贴 =================

    /// <summary>选中区域转成 grid.copy 的参数（列、行；行里只有选中的列，没选中的格子为空）</summary>
    private JObj CopyParams(string format)
    {
        var cells = SelectedCells();
        var rows = cells.Select(x => x.R).Distinct().OrderBy(x => x).ToList();
        var cols = cells.Select(x => x.C).Distinct().OrderBy(x => x).ToList();
        var selected = new HashSet<(int, int)>(cells);
        var rowArr = new JArr();
        foreach (var r in rows)
        {
            var row = new JArr();
            foreach (var c in cols) row.Add(selected.Contains((r, c)) ? Model.Value(r, c) : null);
            rowArr.Add(row);
        }
        var keyIdx = Model.KeyCols.Select(k => Model.Columns.FindIndex(x => x.EditName == k)).ToList();
        var keyRows = new JArr();
        foreach (var r in rows) keyRows.Add(new JArr(keyIdx.Select(i => i >= 0 ? (r < Model.OrigCount ? Model.Original(r, i) : Model.Value(r, i)) : null)));
        return Json.O("format", format, "columns", new JArr(cols.Select(c => (object?)Model.Columns[c].Raw)), "rows", rowArr,
            "table", Model.Table, "db", Model.Db, "dialect", QueryLanguage.StartsWith("sql:", StringComparison.Ordinal) ? QueryLanguage.Substring(4) : QueryLanguage,
            "language", QueryLanguage, "key", Json.A(Model.KeyCols), "key_rows", keyRows);
    }

    public async void Copy(string format = "tsv")
    {
        if (VisRows == 0) return;
        if (format == "json" && Model.DocMode)
        {
            CopyDocs();
            return;
        }
        var p = CopyParams(format);
        try
        {
            var r = await Core.Obj("grid.copy", p);
            if (Clipboard2.SetText(r.Str("text"))) Toast.Success(L.T("grid.copied", "n", p.ArrOrEmpty("rows").Count));
        }
        catch (Exception e)
        {
            if (format != "tsv")
            {
                Toast.Error(e);
                return;
            }
            // 核心不可用时至少能复制成 TSV
            var rows = p.ArrOrEmpty("rows").Select(x => ((JArr)x!).Select(v => GridModel.Plain(v)));
            Clipboard2.SetText(GridModel.Tsv(rows));
        }
    }

    /// <summary>文档类结果复制为 JSON：选中的格子按字段还原成文档（$json 展开、$ext 写成 Extended JSON、没有的字段省略）</summary>
    private void CopyDocs()
    {
        var cells = SelectedCells();
        var rows = cells.Select(x => x.R).Distinct().OrderBy(x => x).ToList();
        var cols = cells.Select(x => x.C).Distinct().OrderBy(x => x).ToList();
        var selected = new HashSet<(int, int)>(cells);
        var docs = new JArr();
        foreach (var r in rows)
        {
            var d = new JObj();
            foreach (var c in cols)
                if (selected.Contains((r, c)) && DocCells.PlainJson(Model.Value(r, c), out var v)) d[Model.Columns[c].EditName] = v;
            docs.Add(d);
        }
        if (Clipboard2.SetText(Json.Pretty(docs))) Toast.Success(L.T("grid.copied", "n", rows.Count));
    }

    public async void Paste()
    {
        if (!Model.Editable) return;
        var text = Clipboard2.GetText();
        if (string.IsNullOrEmpty(text)) return;
        try
        {
            var r = await Core.Obj("grid.parse_paste", Json.O("text", text));
            var data = r.ArrOrEmpty("rows").Select(x => (x as JArr)?.Select(v => v).ToList() ?? new List<object?>()).Where(x => x.Count > 0).ToList();
            if (data.Count == 0) return;
            var skipped = PasteRows(data);
            Toast.Info(L.T("grid.pasted", "n", data.Count));
            if (skipped > 0) Toast.Error(L.T("grid.pasteSkipped", "n", skipped));
        }
        catch (Exception e) { Toast.Error(e); }
    }

    /// <summary>粘贴一片值；返回类型不符而跳过的格子数（文档的特殊类型与 $json 保持类型）</summary>
    private int PasteRows(List<List<object?>> data)
    {
        if (transposed) Transposed = false;
        var m = Main;
        var skipped = 0;
        void Put(int r, int c, object? v)
        {
            if (Model.DocMode && v is string s && Model.CanEdit(r, c))
            {
                if (!DocCells.PasteValue(Model.Value(r, c), s, out var pv))
                {
                    skipped++;
                    return;
                }
                v = pv;
            }
            Model.SetValue(r, c, v);
        }
        Model.Batch(() =>
        {
            // 只有一个值且选了一片：填满选区
            if (data.Count == 1 && data[0].Count == 1 && (m.R1 > m.R0 || m.C1 > m.C0 || extraRanges.Count > 0))
            {
                foreach (var (r, c) in SelectedCells()) Put(r, c, data[0][0]);
                return;
            }
            for (var i = 0; i < data.Count; i++)
            {
                var r = m.R0 + i;
                if (r >= Model.RowCount) r = Model.AddRow();
                for (var j = 0; j < data[i].Count; j++)
                {
                    var vc = m.C0 + j;
                    if (vc >= vis.Count) break;
                    Put(r, vis[vc], data[i][j]);
                }
            }
            anchor = (m.R0, m.C0);
            focus = (Math.Min(Model.RowCount - 1, m.R0 + data.Count - 1), Math.Min(vis.Count - 1, m.C0 + data.Max(x => x.Count) - 1));
            extraRanges.Clear();
        });
        return skipped;
    }

    /// <summary>
    /// 「按此值筛选」：关系库的 WHERE 片段由核心按格式 where 生成；文档库为过滤器 JSON，搜索库为 query string（键值库没有）
    /// </summary>
    private async void FilterByFocus()
    {
        var (r, c) = FocusCell;
        if (r < 0 || c < 0 || FilterRequested == null) return;
        switch (DataModel)
        {
            case "document":
                FilterRequested(DocCells.DocFilterFor(Model.Columns[c].EditName, Model.Value(r, c)));
                return;
            case "search":
                FilterRequested(DocCells.SearchFilterFor(Model.Columns[c].EditName, Model.Value(r, c)));
                return;
            case "keyvalue":
                return;
        }
        var p = Json.O("format", "where", "columns", Json.A(Model.Columns[c].Raw), "rows", Json.A(Json.A(Model.Value(r, c))),
            "table", Model.Table, "db", Model.Db, "dialect", QueryLanguage.StartsWith("sql:", StringComparison.Ordinal) ? QueryLanguage.Substring(4) : QueryLanguage, "language", QueryLanguage);
        try
        {
            var res = await Core.Obj("grid.copy", p);
            var w = res.Str("text").Trim();
            if (w.Length > 0) FilterRequested(w);
        }
        catch (Exception e) { Toast.Error(e); }
    }

    // ================= 列 =================

    public void HideColumn(int dataCol)
    {
        if (vis.Count <= 1) return;
        Model.Columns[dataCol].Hidden = true;
        vis.Remove(dataCol);
        frozen = Math.Min(frozen, vis.Count);
        Select(Math.Min(focus.R, VisRows - 1), Math.Min(focus.C, VisCols - 1), false, false);
        UpdateScrollBars();
        Redraw();
    }

    public void ShowAllColumns()
    {
        foreach (var c in Model.Columns) c.Hidden = false;
        vis.Clear();
        for (var i = 0; i < Model.Columns.Count; i++) vis.Add(i);
        UpdateScrollBars();
        Redraw();
    }

    /// <summary>只显示这些列（工作区工具 columns 参数）</summary>
    public void ShowOnly(IEnumerable<string> names)
    {
        var want = new HashSet<string>(names.Select(n => n.ToLowerInvariant()));
        if (want.Count == 0) return;
        for (var i = 0; i < Model.Columns.Count; i++) Model.Columns[i].Hidden = !want.Contains(Model.Columns[i].Name.ToLowerInvariant());
        if (Model.Columns.All(c => c.Hidden))
        {
            ShowAllColumns();
            return;
        }
        vis.Clear();
        for (var i = 0; i < Model.Columns.Count; i++) if (!Model.Columns[i].Hidden) vis.Add(i);
        UpdateScrollBars();
        Redraw();
    }

    public void FreezeTo(int vc)
    {
        frozen = frozen == vc + 1 ? 0 : vc + 1;
        UpdateScrollBars();
        Redraw();
    }

    private void AutoFit(int vc)
    {
        if (transposed || vc < 0 || vc >= vis.Count) return;
        var c = vis[vc];
        var gt = GlyphText.Get(Theme.UiFont, FontSize);
        var gb = GlyphText.Get(Theme.UiFont, FontSize, bold: true);
        var w = gb.Width(Model.Columns[c].Name) + 18 + (Model.Columns[c].Pk ? 14 : 0);
        var r0 = (int)(scrollY / RowH);
        for (var r = r0; r < Math.Min(Model.RowCount, r0 + 200); r++) w = Math.Max(w, gt.Width(GridModel.Display(Model.Value(r, c), nullText)));
        Model.Columns[c].Width = Math.Round(Math.Max(48, Math.Min(900, w + Pad * 2 + 4)));
        UpdateScrollBars();
        Redraw();
    }

    // ================= 右键菜单 =================

    private ContextMenu BuildMenu(bool onHeader, int vcHeader)
    {
        var items = new List<MenuSpec?>();
        if (onHeader && vcHeader >= 0 && !transposed)
        {
            var dc = vis[vcHeader];
            var col = Model.Columns[dc];
            if (SortRequested != null)
            {
                items.Add(new MenuSpec(L.T("client.grid.sort_asc"), () => SortRequested(col.EditName, "asc"), "arrow-up", Checked: SortColumn == col.EditName && SortDir == "asc"));
                items.Add(new MenuSpec(L.T("client.grid.sort_desc"), () => SortRequested(col.EditName, "desc"), "arrow-down", Checked: SortColumn == col.EditName && SortDir == "desc"));
                if (SortColumn == col.EditName) items.Add(new MenuSpec(L.T("client.grid.sort_none"), () => SortRequested(col.EditName, "")));
                items.Add(MenuSpec.Sep);
            }
            items.Add(new MenuSpec(L.T("client.grid.hide_column"), () => HideColumn(dc), "eye-off", Enabled: vis.Count > 1));
            items.Add(new MenuSpec(L.T("client.grid.show_all_columns"), ShowAllColumns, "eye", Enabled: vis.Count < Model.Columns.Count));
            items.Add(new MenuSpec(frozen == vcHeader + 1 ? L.T("client.grid.unfreeze") : L.T("client.grid.freeze_here"), () => FreezeTo(vcHeader), "pin"));
            items.Add(new MenuSpec(L.T("client.grid.auto_fit"), () => AutoFit(vcHeader), "expand"));
            items.Add(MenuSpec.Sep);
            items.Add(new MenuSpec(L.T("client.grid.copy_column_name"), () => Clipboard2.SetText(col.Name), "copy"));
            return K.Menu(items);
        }
        var (r, c) = FocusCell;
        var hasData = VisRows > 0 && VisCols > 0 && r >= 0 && c >= 0;
        var docMode = Model.DocMode;
        items.Add(new MenuSpec(L.T("grid.copy"), () => Copy("tsv"), "copy", "Ctrl+C", hasData));
        // 文档类结果没有 SQL 的 INSERT / UPDATE / WHERE
        items.Add(new MenuSpec(L.T("grid.copyAs"), Icon: "duplicate", Enabled: hasData, Sub: docMode
            ? new List<MenuSpec>
            {
                new("CSV", () => Copy("csv")),
                new("JSON", () => Copy("json")),
                new("Markdown", () => Copy("markdown")),
            }
            : new List<MenuSpec>
            {
                new("CSV", () => Copy("csv")),
                new("JSON", () => Copy("json")),
                new("INSERT", () => Copy("insert")),
                new("UPDATE", () => Copy("update")),
                new("Markdown", () => Copy("markdown")),
                new(L.T("grid.copyWhere"), () => Copy("where")),
            }));
        if (hasData)
        {
            items.Add(MenuSpec.Sep);
            // 键值库（Redis 键视图）没有筛选条件
            if (FilterRequested != null && DataModel != "keyvalue") items.Add(new MenuSpec(L.T("grid.filterBy"), FilterByFocus, "filter"));
            items.Add(new MenuSpec(L.T("grid.viewValue"), () => OpenValuePanel(r, c), "eye", "Shift+Enter"));
        }
        if (Model.Editable)
        {
            var deleted = hasData && Model.Deleted.Contains(r);
            items.Add(MenuSpec.Sep);
            items.Add(new MenuSpec(L.T("grid.edit"), () => StartEdit(), "edit", "F2", hasData && Model.CanEdit(r, c)));
            items.Add(new MenuSpec(L.T("grid.paste"), Paste, "paste", "Ctrl+V"));
            items.Add(new MenuSpec(L.T("grid.setNull"), SetNull, "null", "Delete", hasData));
            // 关系库：置为默认值；文档：删除字段（键值库的行不是文档，没有这一项）
            if (!docMode) items.Add(new MenuSpec(L.T("grid.setDefault"), SetDefault, null, null, hasData));
            else if (DataModel != "keyvalue") items.Add(new MenuSpec(L.T("grid.deleteField"), DeleteField, "filter-x", null, hasData));
            items.Add(new MenuSpec(L.T("grid.revertCell"), RevertSelected, "undo", null, hasData && SelectedCells().Any(x => Model.IsEdited(x.R, x.C))));
            items.Add(MenuSpec.Sep);
            items.Add(new MenuSpec(L.T("grid.addRow"), () => AddRow(), "row-add", "Alt+Insert"));
            items.Add(new MenuSpec(L.T("grid.cloneRow"), () => AddRow(r), "duplicate", null, hasData));
            items.Add(new MenuSpec(deleted ? L.T("grid.undelete") : L.T("grid.deleteRows"), DeleteSelected, "row-remove", "Alt+Delete", hasData, Danger: !deleted));
        }
        if (hasData && ExtraMenu != null)
        {
            var extra = ExtraMenu(r, c).ToList();
            if (extra.Count > 0)
            {
                items.Add(MenuSpec.Sep);
                items.AddRange(extra);
            }
        }
        items.Add(MenuSpec.Sep);
        items.Add(new MenuSpec(L.T("client.grid.transpose"), ToggleTranspose, "transpose", "Ctrl+Shift+T", Checked: transposed));
        return K.Menu(items);
    }

    // ================= 键盘 =================

    private void OnKey(KeyEventArgs e)
    {
        if (IsEditing) return;
        var ctrl = Keyboard.Modifiers.HasFlag(ModifierKeys.Control);
        var shift = Keyboard.Modifiers.HasFlag(ModifierKeys.Shift);
        var alt = Keyboard.Modifiers.HasFlag(ModifierKeys.Alt);
        var key = e.Key == Key.System ? e.SystemKey : e.Key;
        var page = Math.Max(1, (int)((surface.ActualHeight - HeadH) / RowH) - 1);
        void Move(int dr, int dc)
        {
            if (VisRows == 0 || VisCols == 0) return;
            var r = Math.Max(0, Math.Min(VisRows - 1, focus.R + dr));
            var c = Math.Max(0, Math.Min(VisCols - 1, focus.C + dc));
            Select(r, c, shift, false);
            ScrollIntoView(r, c);
            e.Handled = true;
        }
        switch (key)
        {
            case Key.Up: Move(ctrl ? -focus.R : -1, 0); return;
            case Key.Down: Move(ctrl ? VisRows : 1, 0); return;
            case Key.Left: Move(0, ctrl ? -focus.C : -1); return;
            case Key.Right: Move(0, ctrl ? VisCols : 1); return;
            case Key.PageUp: Move(-page, 0); return;
            case Key.PageDown: Move(page, 0); return;
            case Key.Home: Move(ctrl ? -focus.R : 0, -focus.C); return;
            case Key.End: Move(ctrl ? VisRows : 0, VisCols); return;
            case Key.Tab:
                shift = false;
                Move(0, Keyboard.Modifiers.HasFlag(ModifierKeys.Shift) ? -1 : 1);
                return;
            case Key.Enter when ctrl:
                e.Handled = true;
                SubmitRequested?.Invoke();
                return;
            case Key.Enter when shift:
                e.Handled = true;
                var fc = FocusCell;
                if (fc.R >= 0 && fc.C >= 0) OpenValuePanel(fc.R, fc.C);
                return;
            case Key.Enter:
            case Key.F2:
                e.Handled = true;
                StartEdit();
                return;
            case Key.Escape:
                if (extraRanges.Count > 0 || anchor != focus)
                {
                    extraRanges.Clear();
                    anchor = focus;
                    Redraw();
                    e.Handled = true;
                }
                return;
            case Key.Delete when alt:
            case Key.Back when alt:
                e.Handled = true;
                DeleteSelected();
                return;
            case Key.Insert when alt:
                e.Handled = true;
                AddRow();
                return;
            case Key.Delete:
            case Key.Back:
                if (!Model.Editable) return;
                e.Handled = true;
                SetNull();
                return;
            case Key.Apps:
            case Key.F10 when shift:
                e.Handled = true;
                ShowMenuAt(new Point(ColX(focus.C) + 20, RowY(focus.R) + RowH), false, -1);
                return;
        }
        if (ctrl)
        {
            switch (key)
            {
                case Key.A: e.Handled = true; SelectAll(); return;
                case Key.C: e.Handled = true; Copy(shift ? "csv" : "tsv"); return;
                case Key.V: e.Handled = true; Paste(); return;
                case Key.Z: e.Handled = true; Undo(); return;
                case Key.T when shift: e.Handled = true; ToggleTranspose(); return;
            }
        }
    }

    private void ShowMenuAt(Point p, bool header, int vc)
    {
        var m = BuildMenu(header, vc);
        m.PlacementTarget = surface;
        m.Placement = PlacementMode.RelativePoint;
        m.HorizontalOffset = p.X;
        m.VerticalOffset = p.Y;
        m.IsOpen = true;
    }

    // ================= 绘制与鼠标 =================

    private enum Drag { None, Cells, Rows, Cols, Resize }

    private sealed class Surface : FrameworkElement
    {
        private readonly DataGridView g;
        private Drag drag;
        private int resizeVc;
        private double resizeX0, resizeW0;
        private Point lastMouse;

        public Surface(DataGridView g)
        {
            this.g = g;
            Focusable = true;
            FocusVisualStyle = null;
            ClipToBounds = true;
            Cursor = Cursors.Arrow;
            SnapsToDevicePixels = true;
            TextOptions.SetTextFormattingMode(this, TextFormattingMode.Display);
            KeyboardNavigation.SetTabNavigation(this, KeyboardNavigationMode.None);
            InputMethod.SetIsInputMethodEnabled(this, true);
        }

        private double Ppd => VisualTreeHelper.GetDpi(this).PixelsPerDip;
        private double Snap(double v) { var s = Ppd; return Math.Round(v * s) / s; }

        protected override void OnRenderSizeChanged(SizeChangedInfo info)
        {
            base.OnRenderSizeChanged(info);
            g.UpdateScrollBars();
            g.PositionEditor();
        }

        protected override void OnRender(DrawingContext dc)
        {
            var w = ActualWidth;
            var h = ActualHeight;
            dc.DrawRectangle(Theme.BrushOf(Theme.Bg), null, new Rect(0, 0, w, h));
            var ppd = Ppd;
            var rowH = g.RowH;
            var headH = g.HeadH;
            var gutter = g.GutterW;
            var fs = g.FontSize;
            var gt = GlyphText.Get(Theme.UiFont, fs);
            var gi = GlyphText.Get(Theme.UiFont, fs, italic: true);
            var gb = GlyphText.Get(Theme.UiFont, fs, bold: true);
            var gs = GlyphText.Get(Theme.UiFont, fs - 1.5);
            var lineBrush = Theme.BrushOf(Theme.GridLine);
            var textBrush = Theme.BrushOf(Theme.Text);
            var nullBrush = Theme.BrushOf(Theme.GridNull);
            var faintBrush = Theme.BrushOf(Theme.Text3);
            var selBrush = Theme.BrushOf(Colors2.WithAlpha(Theme.Accent, Theme.Dark ? 0.28 : 0.2));
            var zebra = Theme.BrushOf(Colors2.WithAlpha(Theme.Text, Theme.Dark ? 0.025 : 0.018));
            // 文档没有这个字段：淡色底、不写字（与 NULL 区分）
            var noneBrush = Theme.BrushOf(Colors2.WithAlpha(Theme.Text, Theme.Dark ? 0.06 : 0.045));
            var docMode = g.Model.DocMode;
            var baseOff = Math.Round((rowH - gt.LineHeight) / 2 + gt.Ascent);

            var VR = g.VisRows;
            var VC = g.VisCols;
            var r0 = Math.Max(0, (int)(g.scrollY / rowH));
            var r1 = Math.Min(VR - 1, (int)((g.scrollY + h - headH) / rowH));
            var frozenN = g.FrozenVis;
            var frozenW = g.FrozenWidth;

            // 列范围：冻结列全画；其余只画与可见区相交的
            var cols = new List<(int Vc, double X, double W)>();
            double acc = gutter;
            for (var c = 0; c < VC; c++)
            {
                var cw = g.ColWidth(c);
                var x = c < frozenN ? acc : acc - g.scrollX;
                acc += cw;
                if (c >= frozenN && (x + cw < gutter + frozenW || x > w)) continue;
                cols.Add((c, x, cw));
            }

            void DrawCells(bool frozenPass)
            {
                var clip = frozenPass ? new Rect(gutter, headH, frozenW, Math.Max(0, h - headH)) : new Rect(gutter + frozenW, headH, Math.Max(0, w - gutter - frozenW), Math.Max(0, h - headH));
                dc.PushClip(new RectangleGeometry(clip));
                for (var vr = r0; vr <= r1; vr++)
                {
                    var y = Snap(g.RowY(vr));
                    foreach (var (vc, x0, cw) in cols)
                    {
                        if ((vc < frozenN) != frozenPass) continue;
                        var x = Snap(x0);
                        var r = g.DataRow(vr, vc);
                        var c = g.DataCol(vr, vc);
                        if (r < 0 || c < 0) continue;
                        var state = g.Model.State(r);
                        var cell = new Rect(x, y, cw, rowH);
                        // 底色：新行绿、待删除红、改过的格子黄；斑马纹
                        Brush? bg = state switch
                        {
                            RowState.Inserted => Theme.BrushOf(Theme.GridInserted),
                            RowState.Deleted => Theme.BrushOf(Theme.GridDeleted),
                            _ => g.Model.IsEdited(r, c) ? Theme.BrushOf(Theme.GridModified) : (!g.transposed && vr % 2 == 1 ? zebra : null),
                        };
                        if (bg != null) dc.DrawRectangle(bg, null, cell);
                        var v = g.Model.Value(r, c);
                        var docNone = docMode && DocCells.IsNone(v);
                        if (docNone) dc.DrawRectangle(noneBrush, null, cell);
                        if (g.InSel(vr, vc)) dc.DrawRectangle(selBrush, null, cell);
                        var col = g.Model.Columns[c];
                        var special = GridModel.IsSpecial(v);
                        var numCell = DocCells.IsNumeric(v);
                        var face = special ? gi : gt;
                        var text = docNone ? "" : GridModel.Display(v, g.nullText);
                        var layout = face.Measure(text);
                        var maxW = cw - Pad * 2;
                        var tx = (col.Numeric || numCell) && !special ? x + cw - Pad - Math.Min(layout.Width, maxW) : x + Pad;
                        var brush = state == RowState.Deleted ? faintBrush : special ? nullBrush : v is JObj && !numCell ? Theme.BrushOf(Theme.Syntax("string")) : textBrush;
                        face.Draw(dc, layout, tx, y + baseOff, maxW, brush, ppd);
                        if (state == RowState.Deleted)
                        {
                            var sy = Snap(y + rowH / 2);
                            dc.DrawRectangle(faintBrush, null, new Rect(x + Pad - 1, sy, Math.Min(layout.Width, maxW) + 2, 1));
                        }
                        dc.DrawRectangle(lineBrush, null, new Rect(Snap(x + cw) - 1 / ppd, y, 1 / ppd, rowH));
                    }
                    dc.DrawRectangle(lineBrush, null, new Rect(frozenPass ? gutter : gutter + frozenW, Snap(y + rowH) - 1 / ppd, w, 1 / ppd));
                }
                // 焦点单元格边框
                if (VR > 0 && VC > 0 && (g.focus.C < frozenN) == frozenPass && g.focus.R >= r0 && g.focus.R <= r1)
                {
                    var fx = Snap(g.ColX(g.focus.C));
                    var fy = Snap(g.RowY(g.focus.R));
                    var pen = new Pen(Theme.BrushOf(Theme.Accent), 2);
                    dc.DrawRectangle(null, pen, new Rect(fx + 1, fy + 1, Math.Max(0, g.ColWidth(g.focus.C) - 2), rowH - 2));
                }
                dc.Pop();
            }

            if (VR > 0)
            {
                DrawCells(false);
                if (frozenN > 0)
                {
                    DrawCells(true);
                    dc.DrawRectangle(Theme.BrushOf(Theme.BorderStrong), null, new Rect(Snap(gutter + frozenW) - 1 / ppd, 0, 1 / ppd, h));
                }
            }
            else if (VC > 0 || g.Model.Columns.Count > 0)
            {
                var msg = gt.Measure(L.T("grid.noRows"));
                gt.Draw(dc, msg, Math.Max(gutter + 12, (w - msg.Width) / 2), headH + 36, w, faintBrush, ppd);
            }

            // 表头
            var headBg = Theme.BrushOf(Theme.GridHeader);
            dc.DrawRectangle(headBg, null, new Rect(0, 0, w, headH));
            void DrawHeader(bool frozenPass)
            {
                var clip = frozenPass ? new Rect(gutter, 0, frozenW, headH) : new Rect(gutter + frozenW, 0, Math.Max(0, w - gutter - frozenW), headH);
                dc.PushClip(new RectangleGeometry(clip));
                foreach (var (vc, x0, cw) in cols)
                {
                    if ((vc < frozenN) != frozenPass) continue;
                    var x = Snap(x0);
                    var colSelected = VR > 0 && g.Ranges.Any(rg => vc >= rg.C0 && vc <= rg.C1 && rg.R0 == 0 && rg.R1 == VR - 1);
                    if (colSelected) dc.DrawRectangle(selBrush, null, new Rect(x, 0, cw, headH));
                    string title;
                    GridColumn? col = null;
                    if (g.transposed) title = L.T("client.grid.record", "n", g.record + 1 + g.RowOffset);
                    else
                    {
                        col = g.Model.Columns[g.vis[vc]];
                        title = col.Name;
                    }
                    var tx = x + Pad;
                    if (col?.Pk == true)
                    {
                        IconSet.Draw(dc, "key", new Rect(tx, (headH - 11) / 2, 11, 11), Theme.BrushOf(Theme.Warning), 2);
                        tx += 14;
                    }
                    var sortW = g.SortRequested != null && col != null ? 16 : 0;
                    var nameL = gb.Measure(title);
                    var avail = x + cw - Pad - sortW - tx;
                    gb.Draw(dc, nameL, tx, Math.Round((headH - gb.LineHeight) / 2 + gb.Ascent), avail, textBrush, ppd);
                    if (col != null && col.Type.Length > 0 && nameL.Width + 30 < avail)
                    {
                        var typeL = gs.Measure(col.Type.ToLowerInvariant());
                        gs.Draw(dc, typeL, tx + nameL.Width + 6, Math.Round((headH - gs.LineHeight) / 2 + gs.Ascent), avail - nameL.Width - 6, faintBrush, ppd);
                    }
                    if (sortW > 0 && col != null)
                    {
                        var active = g.SortColumn == col.EditName && g.SortDir.Length > 0;
                        var icon = active && g.SortDir == "desc" ? "arrow-down" : "arrow-up";
                        IconSet.Draw(dc, icon, new Rect(x + cw - Pad - 12, (headH - 12) / 2, 12, 12), active ? Theme.BrushOf(Theme.Accent) : Theme.BrushOf(Colors2.WithAlpha(Theme.Text3, 0.55)), 2);
                    }
                    dc.DrawRectangle(lineBrush, null, new Rect(Snap(x + cw) - 1 / ppd, 4, 1 / ppd, headH - 8));
                }
                dc.Pop();
            }
            DrawHeader(false);
            if (frozenN > 0) DrawHeader(true);
            dc.DrawRectangle(Theme.BrushOf(Theme.Border), null, new Rect(0, Snap(headH) - 1 / ppd, w, 1 / ppd));

            // 行号栏
            dc.PushClip(new RectangleGeometry(new Rect(0, headH, gutter, Math.Max(0, h - headH))));
            dc.DrawRectangle(headBg, null, new Rect(0, headH, gutter, h - headH));
            for (var vr = r0; vr <= r1; vr++)
            {
                var y = Snap(g.RowY(vr));
                if (g.transposed)
                {
                    var c = g.DataCol(vr, 0);
                    var col = g.Model.Columns[c];
                    if (g.InSel(vr, 0)) dc.DrawRectangle(selBrush, null, new Rect(0, y, gutter, rowH));
                    var tx = 8.0;
                    if (col.Pk)
                    {
                        IconSet.Draw(dc, "key", new Rect(tx, y + (rowH - 11) / 2, 11, 11), Theme.BrushOf(Theme.Warning), 2);
                        tx += 14;
                    }
                    gb.Draw(dc, gb.Measure(col.Name), tx, y + baseOff, gutter - tx - 6, textBrush, ppd);
                }
                else
                {
                    var r = vr;
                    var state = g.Model.State(r);
                    if (g.RowFullySelected(vr)) dc.DrawRectangle(selBrush, null, new Rect(0, y, gutter, rowH));
                    else if (vr == g.focus.R) dc.DrawRectangle(Theme.BrushOf(Theme.Hover), null, new Rect(0, y, gutter, rowH));
                    if (state != RowState.None)
                    {
                        var mark = state switch { RowState.Inserted => Theme.Success, RowState.Deleted => Theme.Danger, _ => Theme.Warning };
                        dc.DrawRectangle(Theme.BrushOf(mark), null, new Rect(0, y + 1, 3, rowH - 2));
                        var sym = state switch { RowState.Inserted => "+", RowState.Deleted => "−", _ => "*" };
                        var sl = gb.Measure(sym);
                        gb.Draw(dc, sl, 7, y + baseOff, 12, Theme.BrushOf(mark), ppd);
                    }
                    if (r < g.Model.OrigCount)
                    {
                        var num = gs.Measure((r + 1 + g.RowOffset).ToString(CultureInfo.InvariantCulture));
                        gs.Draw(dc, num, gutter - 8 - num.Width, y + Math.Round((rowH - gs.LineHeight) / 2 + gs.Ascent), gutter, faintBrush, ppd);
                    }
                }
                dc.DrawRectangle(lineBrush, null, new Rect(0, Snap(y + rowH) - 1 / ppd, gutter, 1 / ppd));
            }
            dc.Pop();
            dc.DrawRectangle(Theme.BrushOf(Theme.Border), null, new Rect(Snap(gutter) - 1 / ppd, 0, 1 / ppd, h));
            // 左上角
            dc.DrawRectangle(headBg, null, new Rect(0, 0, gutter - 1 / ppd, headH - 1 / ppd));
        }

        // ---------- 命中测试 ----------

        private enum Zone { None, Corner, Header, HeaderSort, HeaderResize, Gutter, Cell }

        private (Zone Z, int R, int C) Hit(Point p)
        {
            var gutter = g.GutterW;
            var headH = g.HeadH;
            int ColAt(double x)
            {
                for (var c = 0; c < g.VisCols; c++)
                {
                    var cx = g.ColX(c);
                    if (c >= g.FrozenVis && cx + g.ColWidth(c) < gutter + g.FrozenWidth) continue;
                    if (x >= cx && x < cx + g.ColWidth(c)) return c;
                }
                return -1;
            }
            if (p.Y < headH)
            {
                if (p.X < gutter) return (Zone.Corner, -1, -1);
                // 列边界附近：调宽
                for (var c = 0; c < g.VisCols; c++)
                {
                    var right = g.ColX(c) + g.ColWidth(c);
                    if (Math.Abs(p.X - right) <= 4 && !g.transposed) return (Zone.HeaderResize, -1, c);
                }
                var hc = ColAt(p.X);
                if (hc < 0) return (Zone.None, -1, -1);
                if (g.SortRequested != null && !g.transposed && p.X > g.ColX(hc) + g.ColWidth(hc) - Pad - 16) return (Zone.HeaderSort, -1, hc);
                return (Zone.Header, -1, hc);
            }
            var vr = (int)((p.Y - headH + g.scrollY) / g.RowH);
            if (vr < 0 || vr >= g.VisRows) return (Zone.None, -1, -1);
            if (p.X < gutter) return (Zone.Gutter, vr, -1);
            var vc = ColAt(p.X);
            return vc < 0 ? (Zone.None, vr, -1) : (Zone.Cell, vr, vc);
        }

        protected override void OnMouseMove(MouseEventArgs e)
        {
            base.OnMouseMove(e);
            var p = e.GetPosition(this);
            lastMouse = p;
            if (drag == Drag.Resize)
            {
                var w = Math.Max(36, Math.Min(1600, resizeW0 + p.X - resizeX0));
                g.Model.Columns[g.vis[resizeVc]].Width = Math.Round(w);
                g.UpdateScrollBars();
                g.PositionEditor();
                InvalidateVisual();
                return;
            }
            if (drag != Drag.None && e.LeftButton == MouseButtonState.Pressed)
            {
                AutoScroll(p);
                var (z, r, c) = Hit(new Point(Math.Max(g.GutterW + 1, Math.Min(p.X, ActualWidth - 1)), Math.Max(g.HeadH + 1, Math.Min(p.Y, ActualHeight - 1))));
                if (drag == Drag.Cells && z == Zone.Cell && (r, c) != g.focus) { g.focus = (r, c); InvalidateVisual(); }
                else if (drag == Drag.Rows && r >= 0 && r != g.focus.R) { g.focus = (r, Math.Max(0, g.VisCols - 1)); InvalidateVisual(); }
                else if (drag == Drag.Cols && c >= 0 && c != g.focus.C) { g.focus = (Math.Max(0, g.VisRows - 1), c); InvalidateVisual(); }
                return;
            }
            var hit = Hit(p);
            Cursor = hit.Z == Zone.HeaderResize ? Cursors.SizeWE : Cursors.Arrow;
        }

        private void AutoScroll(Point p)
        {
            var dy = p.Y < g.HeadH ? -g.RowH : p.Y > ActualHeight ? g.RowH : 0;
            var dx = p.X > ActualWidth ? 30 : p.X < g.GutterW + g.FrozenWidth && drag == Drag.Cells && g.scrollX > 0 ? -30 : 0;
            if (dx != 0 || dy != 0) g.SetScroll(g.scrollX + dx, g.scrollY + dy);
        }

        protected override void OnMouseLeftButtonDown(MouseButtonEventArgs e)
        {
            base.OnMouseLeftButtonDown(e);
            if (g.IsEditing) g.CommitEdit(0, 0);
            Focus();
            Keyboard.Focus(this);
            var p = e.GetPosition(this);
            var (z, r, c) = Hit(p);
            var shift = Keyboard.Modifiers.HasFlag(ModifierKeys.Shift);
            var ctrl = Keyboard.Modifiers.HasFlag(ModifierKeys.Control);
            switch (z)
            {
                case Zone.HeaderResize:
                    if (e.ClickCount == 2)
                    {
                        g.AutoFit(c);
                        break;
                    }
                    drag = Drag.Resize;
                    resizeVc = c;
                    resizeX0 = p.X;
                    resizeW0 = g.ColWidth(c);
                    CaptureMouse();
                    break;
                case Zone.HeaderSort:
                {
                    var col = g.Model.Columns[g.vis[c]];
                    var cur = g.SortColumn == col.EditName ? g.SortDir : "";
                    g.SortRequested?.Invoke(col.EditName, cur == "" ? "asc" : cur == "asc" ? "desc" : "");
                    break;
                }
                case Zone.Header:
                    g.SelectColumn(c, shift, ctrl);
                    drag = Drag.Cols;
                    CaptureMouse();
                    break;
                case Zone.Corner:
                    g.SelectAll();
                    break;
                case Zone.Gutter:
                    if (g.transposed) g.Select(r, 0, shift, ctrl);
                    else g.SelectRow(r, shift, ctrl);
                    drag = g.transposed ? Drag.Cells : Drag.Rows;
                    CaptureMouse();
                    break;
                case Zone.Cell:
                    if (e.ClickCount == 2 && !shift && !ctrl)
                    {
                        g.Select(r, c, false, false);
                        g.StartEdit();
                        e.Handled = true;
                        return;
                    }
                    g.Select(r, c, shift, ctrl);
                    drag = Drag.Cells;
                    CaptureMouse();
                    break;
            }
            e.Handled = true;
        }

        protected override void OnMouseLeftButtonUp(MouseButtonEventArgs e)
        {
            base.OnMouseLeftButtonUp(e);
            if (drag != Drag.None)
            {
                drag = Drag.None;
                ReleaseMouseCapture();
                g.SelectionChanged?.Invoke();
            }
        }

        protected override void OnMouseRightButtonDown(MouseButtonEventArgs e)
        {
            base.OnMouseRightButtonDown(e);
            Focus();
            var p = e.GetPosition(this);
            var (z, r, c) = Hit(p);
            if (z == Zone.Cell && !g.InSel(r, c)) g.Select(r, c, false, false);
            if (z == Zone.Gutter && !g.InSel(r, 0) && !g.transposed) g.SelectRow(r, false, false);
            var header = z is Zone.Header or Zone.HeaderSort or Zone.HeaderResize;
            g.ShowMenuAt(p, header, c);
            e.Handled = true;
        }

        protected override void OnMouseWheel(MouseWheelEventArgs e)
        {
            base.OnMouseWheel(e);
            var lines = SystemParameters.WheelScrollLines > 0 ? SystemParameters.WheelScrollLines : 3;
            var delta = -e.Delta / 120.0 * lines * g.RowH;
            if (Keyboard.Modifiers.HasFlag(ModifierKeys.Shift)) g.SetScroll(g.scrollX + delta * 2, g.scrollY);
            else g.SetScroll(g.scrollX, g.scrollY + delta);
            e.Handled = true;
        }

        protected override void OnKeyDown(KeyEventArgs e)
        {
            base.OnKeyDown(e);
            g.OnKey(e);
        }

        protected override void OnTextInput(TextCompositionEventArgs e)
        {
            base.OnTextInput(e);
            if (g.IsEditing || string.IsNullOrEmpty(e.Text) || Keyboard.Modifiers.HasFlag(ModifierKeys.Control)) return;
            if (e.Text[0] < 32) return;
            g.StartEdit(e.Text);
            e.Handled = true;
        }
    }
}
