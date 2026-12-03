using System.Windows;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 存储目标（网页版 TargetsPane.vue）：名称与类型、占用（Lemi 记录的汇总，可实际统计）、使用它的计划；测试连接、编辑、删除（被计划使用时不能删）。
/// 备份页「存储目标」分区与设置里的「存储目标」页共用；放在设置页（本身会滚动）时 scroll 为 false、不单列「计划」。
/// </summary>
internal sealed class BackupTargetsPane : BackupPane
{
    private readonly bool wide;
    private string testing = "", measuring = "";
    private readonly Dictionary<string, JObj> actual = new(StringComparer.Ordinal);

    public BackupTargetsPane(BackupData data, BackupTab? tab, bool scroll) : base(data, tab)
    {
        wide = scroll;
        Render();
    }

    private bool CanManage(JObj tg) => Data.AtLeast("admin") && (tg.Str("kind") != "local" || Data.InstanceAdmin);

    public override void Render()
    {
        if (!Data.Loaded)
        {
            Child = wide ? Layout(null, Loading()) : Loading();
            return;
        }
        if (Data.Targets.Count == 0)
        {
            var add = Data.AtLeast("admin") ? K.Button(L.T("backup.targets.new"), () => Edit(null), "plus") : null;
            var empty = BackupUi.Empty("cloud-up", L.T("backup.targets.empty"), L.T("backup.targets.emptyHint"), add);
            Child = wide ? Layout(null, K.Scroll(empty)) : K.Col(8, ErrorNote(), empty);
            return;
        }
        var cols = new List<BackupTable.Col> { new(L.T("common.name"), new GridLength(1.3, GridUnitType.Star)) };
        if (wide)
        {
            cols.Add(new(L.T("backup.targets.kind"), new GridLength(150)));
            cols.Add(new(L.T("backup.sections.plans"), new GridLength(1, GridUnitType.Star)));
        }
        cols.Add(new(L.T("backup.targets.usage"), new GridLength(180)));
        cols.Add(new("", new GridLength(Data.AtLeast("admin") ? 250 : 120)));
        var table = new BackupTable(cols, wide);
        foreach (var tg in Data.Targets) AddTarget(table, tg);
        Child = wide ? Layout(null, table) : K.Col(8, ErrorNote(), K.Box(table, null, 6, TK.Border));
    }

    private UIElement? ErrorNote() => Data.Error.Length > 0 ? BackupUi.Note("danger", Data.Error) : null;

    private void AddTarget(BackupTable table, JObj tg)
    {
        var id = tg.Str("id");
        var kind = tg.Str("kind");
        var used = Data.PlansUsing(id);
        var manage = CanManage(tg);
        var usedText = string.Join("、", used.Select(p => p.Str("name")));

        var nameCol = K.Col(2, K.Text(tg.Str("name"), 12.5, TK.Text, FontWeights.SemiBold));
        if (!wide)
        {
            nameCol.Children.Add(K.Faint(Data.KindName(kind), 11.5));
            if (used.Count > 0) nameCol.Children.Add(K.Row(4, K.Icon("archive", 11, TK.Text3), K.Grow(K.Faint(usedText, 11.5))));
        }
        var name = K.Row(8, K.Top(K.Margin(K.Icon(BackupUi.KindIcon(kind), 16, TK.Text2), 0, 1, 0, 0)), K.Grow(nameCol));

        var usage = tg.Obj("usage");
        var use = K.Col(2, K.Row(6, K.Text(BackupFmt.Bytes(usage?.Num("bytes") ?? 0), 12.5, TK.Text, FontWeights.SemiBold), K.Faint(L.T("backup.summary.files", "n", usage?.Num("files") ?? 0), 11.5)));
        if (actual.TryGetValue(id, out var a))
            use.Children.Add(K.Faint(L.T("backup.targets.usageActualResult", "files", a.Num("files"), "size", BackupFmt.Bytes(a.Num("bytes"))), 11.5));

        var acts = K.Row(4);
        if (Data.AtLeast("admin"))
            acts.Children.Add(testing == id ? BackupUi.BusyButton(L.T("backup.targets.testing"), 24) : BackupUi.Small(L.T("backup.targets.test"), () => Ui.Run(() => Test(tg)), "plug", BtnKind.Ghost));
        acts.Children.Add(measuring == id ? BackupUi.BusyButton(L.T("backup.targets.usageActual"), 24) : BackupUi.Small(L.T("backup.targets.usageActual"), () => Ui.Run(() => Measure(tg)), null, BtnKind.Ghost));
        if (manage)
        {
            acts.Children.Add(K.IconButton("edit", L.T("common.edit"), () => Edit(tg), 14, 24));
            var del = K.IconButton("trash", used.Count > 0 ? L.T("backup.targets.inUse") : L.T("common.delete"), () => Ui.Run(() => Remove(tg)), 14, 24);
            del.IsEnabled = used.Count == 0;
            // 禁用的按钮也要能看到「正被备份计划使用」的提示
            if (used.Count > 0) System.Windows.Controls.ToolTipService.SetShowOnDisabled(del, true);
            acts.Children.Add(del);
        }
        acts.HorizontalAlignment = HorizontalAlignment.Right;

        var cells = new List<UIElement?> { name };
        if (wide)
        {
            cells.Add(K.Text(Data.KindName(kind), 12, TK.Text2));
            cells.Add(used.Count > 0 ? K.Row(4, K.Icon("archive", 12, TK.Text3), K.Grow(K.Text(usedText, 12, TK.Text2))) : null);
        }
        cells.Add(use);
        cells.Add(acts);
        var menu = new MenuSpec?[]
        {
            Data.AtLeast("admin") ? new MenuSpec(L.T("backup.targets.test"), () => Ui.Run(() => Test(tg)), "plug") : null,
            new MenuSpec(L.T("backup.targets.usageActual"), () => Ui.Run(() => Measure(tg)), "refresh"),
            manage ? MenuSpec.Sep : null,
            manage ? new MenuSpec(L.T("common.edit") + "…", () => Edit(tg), "edit") : null,
            manage ? new MenuSpec(L.T("common.delete"), () => Ui.Run(() => Remove(tg)), "trash", Enabled: used.Count == 0, Danger: true) : null,
        };
        table.Add(cells, dbl: manage ? () => Edit(tg) : null, menu: menu);
    }

    private void Edit(JObj? tg) => BackupTargetEditor.Open(Data, tg, this, _ => Ui.Run(() => Data.Load(withRuns: Tab != null)));

    /// <summary>测试连接：SFTP 还没确认指纹或指纹变了时打开编辑框确认（同网页版）</summary>
    private async Task Test(JObj tg)
    {
        testing = tg.Str("id");
        Render();
        try
        {
            var r = await Core.Post(Data.Server, Data.P($"/targets/{tg.Str("id")}/test"));
            Toast.Success(L.T("backup.targets.testOk", "ms", r.Num("latency_ms")));
        }
        catch (Exception e)
        {
            Toast.Error(e);
            if (Errors.Code(e).StartsWith("sftp_host_key", StringComparison.Ordinal) && CanManage(tg)) Edit(tg);
        }
        finally
        {
            testing = "";
            Render();
        }
    }

    /// <summary>统计实际占用：列目录得到的文件数与大小（Lemi 的记录可能与实际不符，例如有人手动删过文件）</summary>
    private async Task Measure(JObj tg)
    {
        measuring = tg.Str("id");
        Render();
        try
        {
            var r = await Core.Get(Data.Server, Data.P($"/targets/{tg.Str("id")}/usage"), Json.O("actual", 1));
            if (r.Obj("actual") is { } a) actual[tg.Str("id")] = a;
        }
        catch (Exception e) { Toast.Error(e); }
        finally
        {
            measuring = "";
            Render();
        }
    }

    private async Task Remove(JObj tg)
    {
        if (!Dialogs.Confirm(L.T("common.delete"), L.T("backup.targets.deleteConfirm", "name", tg.Str("name")), L.T("common.delete"), true)) return;
        try
        {
            await Core.Delete(Data.Server, Data.P("/targets/" + tg.Str("id")));
            await Data.Load(withRuns: Tab != null);
        }
        catch (Exception e) { Toast.Error(e); }
    }
}
