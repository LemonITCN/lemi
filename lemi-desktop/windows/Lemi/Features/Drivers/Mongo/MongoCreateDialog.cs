using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 新建库、新建集合（接管 /nav 动作 create_database、new_collection；参数同网页版 ui.ts 的 actionFields，docs/drivers/mongodb.md §8）：
///   新建库：库名 + 第一个集合（MongoDB 的库在第一个集合创建时才存在；库名也可以写成「库名.集合名」）；
///   新建集合：集合名 + 集合选项（JSON 原文照传，字段顺序保留；可插入常用选项的模板）。
/// 填完先预览将执行的命令（POST /actions execute=false），确认后执行（execute=true）；改了参数要重新预览。
/// </summary>
internal sealed class MongoCreateDialog : Dialog
{
    private readonly NodeContext ctx;
    private readonly string action;
    private readonly Field nameField;
    private readonly Field? collField;
    private readonly MongoCodeEditor? optionsEditor;
    private readonly MongoCodeEditor planView;
    private readonly Border planBox, planFrame, errorBox;
    private readonly StackPanel planNotes = new();
    private readonly TextBlock errorText;
    private readonly Btn previewBtn, runBtn;
    private JObj? planParams;
    private bool busy;

    private bool IsDatabase => action == "create_database";

    /// <summary>打开对话框；执行成功后刷新对象树</summary>
    public static void Open(NodeContext ctx, string action)
    {
        var d = new MongoCreateDialog(ctx, action);
        if (d.ShowModal()) ctx.Refresh();
    }

    /// <param name="sample">自测用：预先填好的参数与预览结果（不访问网络）</param>
    public MongoCreateDialog(NodeContext ctx, string action, (JObj Params, JObj Plan)? sample = null)
        : base(action == "create_database" ? L.T("explorer.actTitle.create_database") : L.T("explorer.actTitle.new_collection", "name", ctx.Db.Length > 0 ? ctx.Db : ctx.Node.Str("name")), 600)
    {
        this.ctx = ctx;
        this.action = action;
        nameField = new Field("", IsDatabase ? "app" : "orders", mono: true);
        nameField.Changed += _ => Invalidate();
        nameField.Submitted += () => Ui.Run(Preview);
        var form = new StackPanel();
        if (IsDatabase)
        {
            collField = new Field("", "items", mono: true);
            collField.Changed += _ => Invalidate();
            collField.Submitted += () => Ui.Run(Preview);
            form.Children.Add(K.FormRow(L.T("win.mongo.act.dbName"), nameField, null, 116));
            form.Children.Add(K.FormRow(L.T("mongodb.act.collection"), collField, L.T("win.mongo.act.firstCollHint"), 116));
        }
        else
        {
            form.Children.Add(K.FormRow(L.T("win.mongo.act.collName"), nameField, null, 116));
            optionsEditor = new MongoCodeEditor("json", "", "{\"capped\": true, \"size\": 1048576}", lineNumbers: false);
            optionsEditor.Changed += Invalidate;
            Btn? tpl = null;
            tpl = K.ToolButton(L.T("win.mongo.act.template"), "template", () => K.ShowMenuBelow(tpl!, Templates()));
            var head = K.Row(4, K.Text(L.T("mongodb.act.options"), 12, TK.Text2), K.Info(L.T("win.mongo.act.optionsHint")), K.Spacer(), tpl);
            head.Margin = new Thickness(0, 0, 0, 4);
            var editor = K.Height(MongoUi.Framed(optionsEditor), 150);
            form.Children.Add(K.Col(0, head, editor));
        }
        planView = new MongoCodeEditor("mongo", "", readOnly: true, lineNumbers: false);
        planFrame = K.Height(MongoUi.Framed(planView, TK.Border), 96);
        planBox = K.Box(K.Col(6, planNotes, planFrame), null);
        planBox.Margin = new Thickness(0, 12, 0, 0);
        planBox.Visibility = Visibility.Collapsed;
        errorText = K.Text("", 12, TK.Danger, wrap: true);
        errorBox = K.Box(K.Row(6, K.Top(K.Margin(K.Icon("error", 14, TK.Danger), 0, 1, 0, 0)), K.Grow(errorText)), TK.DangerSoft, 6, null, new Thickness(10, 7, 10, 7));
        errorBox.Margin = new Thickness(0, 10, 0, 0);
        errorBox.Visibility = Visibility.Collapsed;
        SetBody(K.Col(0, form, planBox, errorBox));

        AddButton(L.T("common.cancel"), Cancel);
        previewBtn = AddButton(L.T("explorer.actPreview"), () => Ui.Run(Preview), BtnKind.Secondary, "code");
        runBtn = AddButton(L.T("explorer.actRun"), () => Ui.Run(Run), ctx.Conn.IsProd ? BtnKind.Danger : BtnKind.Primary, "play");
        runBtn.IsEnabled = false;
        Loaded += (_, _) => nameField.FocusInput();

        if (sample is { } s)
        {
            nameField.Text = s.Params.Str("name");
            if (collField != null) collField.Text = s.Params.Str("collection");
            optionsEditor?.SetText(s.Params.Str("options"));
            ShowPlan(s.Plan);
            planParams = s.Params;
            runBtn.IsEnabled = true;
        }
    }

    // ================= 参数 =================

    /// <summary>表单 → params（同网页版 actionParams：必填为空、JSON 不合法时就地报错，返回 null）</summary>
    private JObj? Params()
    {
        var p = new JObj();
        var name = nameField.Text.Trim();
        if (name.Length == 0) return Bad(IsDatabase ? L.T("win.mongo.act.dbName") : L.T("win.mongo.act.collName"));
        p["name"] = name;
        if (IsDatabase)
        {
            var coll = collField!.Text.Trim();
            // 库名写成「库名.集合名」时第一个集合可以不填（服务端拆开）
            if (coll.Length == 0 && name.IndexOf('.') < 0) return Bad(L.T("mongodb.act.collection"));
            if (coll.Length > 0) p["collection"] = coll;
            return p;
        }
        var opts = optionsEditor!.Text.Trim();
        if (opts.Length > 0)
        {
            try
            {
                if (!MongoJson.Parse(opts).IsObject) return Bad(L.T("mongodb.act.options"));
            }
            catch (MongoJsonError e)
            {
                ShowErr(L.T("mongodb.doc.syntax", "line", e.Line, "col", e.Col, "msg", e.Message));
                optionsEditor.MarkError(e.Pos);
                return null;
            }
            // 原文照传：集合选项的字段顺序保留
            p["options"] = opts;
        }
        return p;
    }

    private JObj? Bad(string field)
    {
        ShowErr(L.T("explorer.actFieldBad", "field", field));
        return null;
    }

    private JObj ActionBody(JObj p, bool execute)
    {
        var b = Json.O("action", action, "db", ctx.Db, "table", ctx.Table, "params", p, "execute", execute);
        if (ctx.Catalog.Length > 0) b["catalog"] = ctx.Catalog;
        return b;
    }

    // ================= 预览与执行 =================

    private async Task Preview()
    {
        if (busy) return;
        HideErr();
        var p = Params();
        if (p == null) return;
        busy = true;
        Sync();
        try
        {
            var r = await Core.Post(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/actions", ActionBody(p, false));
            ShowPlan(r);
            planParams = r.Strs("statements").Count > 0 ? p : null;
        }
        catch (Exception e)
        {
            planParams = null;
            ShowErr(Errors.Text(e));
        }
        finally
        {
            busy = false;
            Sync();
        }
    }

    private async Task Run()
    {
        if (busy || planParams == null) return;
        var p = planParams;
        busy = true;
        Sync();
        try
        {
            var r = await Core.Post(ctx.Conn.Server.Id, $"/connections/{ctx.Conn.Id}/actions", ActionBody(p, true));
            var failedAt = r.Int("failed_at", -1);
            if (failedAt >= 0)
            {
                ShowErr(L.T("explorer.actFailed", "n", failedAt + 1, "applied", r.Int("applied"), "err", r.Str("error")));
                return;
            }
            var created = IsDatabase ? p.Str("name").Split('.')[0] : p.Str("name");
            Toast.Success(L.T("explorer.actDone", "name", created));
            Accept();
        }
        catch (Exception e) { ShowErr(Errors.Text(e)); }
        finally
        {
            busy = false;
            Sync();
        }
    }

    private void ShowPlan(JObj r)
    {
        planNotes.Children.Clear();
        foreach (var w in r.Strs("warnings")) planNotes.Children.Add(Note("warning", w, TK.Warning));
        var statements = r.Strs("statements");
        if (statements.Count == 0) planNotes.Children.Add(Note("info", L.T("explorer.actNothing"), TK.Text2));
        planView.SetText(string.Join("\n", statements));
        planFrame.Visibility = statements.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        planBox.Visibility = Visibility.Visible;
    }

    private static FrameworkElement Note(string icon, string text, string fg) =>
        K.Row(6, K.Top(K.Margin(K.Icon(icon, 14, fg), 0, 1, 0, 0)), K.Grow(K.Text(text, 12, fg, wrap: true)));

    /// <summary>参数改了：之前的预览作废，要重新预览才能执行</summary>
    private void Invalidate()
    {
        if (planParams == null && planBox.Visibility != Visibility.Visible && errorBox.Visibility != Visibility.Visible) return;
        planParams = null;
        planBox.Visibility = Visibility.Collapsed;
        HideErr();
        Sync();
    }

    private void Sync()
    {
        previewBtn.IsEnabled = !busy;
        runBtn.IsEnabled = !busy && planParams != null;
    }

    private void ShowErr(string message)
    {
        errorText.Text = message;
        errorBox.Visibility = message.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
    }

    private void HideErr() => ShowErr("");

    protected override bool CanCancel() => !busy;

    // ================= 集合选项模板 =================

    private IEnumerable<MenuSpec?> Templates() => new MenuSpec?[]
    {
        new(L.T("win.mongo.tpl.capped"), () => Merge("{\"capped\": true, \"size\": 1048576, \"max\": 10000}")),
        new(L.T("win.mongo.tpl.timeseries"), () => Merge("{\"timeseries\": {\"timeField\": \"ts\", \"metaField\": \"meta\", \"granularity\": \"seconds\"}, \"expireAfterSeconds\": 2592000}")),
        new(L.T("win.mongo.tpl.clustered"), () => Merge("{\"clusteredIndex\": {\"key\": {\"_id\": 1}, \"unique\": true}}")),
        new(L.T("designer.col.collation"), () => Merge("{\"collation\": {\"locale\": \"zh\", \"strength\": 2}}")),
        new(L.T("structure.validator"), () => Merge("{\"validator\": {\"$jsonSchema\": {\"bsonType\": \"object\", \"required\": [\"name\"], \"properties\": {\"name\": {\"bsonType\": \"string\"}}}}, \"validationLevel\": \"strict\", \"validationAction\": \"error\"}")),
    };

    /// <summary>把模板里的选项并进现有内容（已有的字段不动）；现有内容不是合法 JSON 对象时就地报错</summary>
    private void Merge(string template)
    {
        if (optionsEditor == null) return;
        var t = MongoJson.Parse(template);
        var cur = optionsEditor.Text.Trim();
        MongoJson merged;
        if (cur.Length == 0) merged = t;
        else
        {
            MongoJson existing;
            try { existing = MongoJson.Parse(cur); }
            catch (MongoJsonError e)
            {
                ShowErr(L.T("mongodb.doc.syntax", "line", e.Line, "col", e.Col, "msg", e.Message));
                optionsEditor.MarkError(e.Pos);
                return;
            }
            if (!existing.IsObject)
            {
                ShowErr(L.T("explorer.actFieldBad", "field", L.T("mongodb.act.options")));
                return;
            }
            merged = MongoJson.Obj(existing.Fields.Concat(t.Fields.Where(f => existing.Field(f.Key) == null)));
        }
        optionsEditor.ReplaceAll(merged.Print());
        optionsEditor.FocusEditor();
    }
}
