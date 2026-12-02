using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>DDL 标签（网页版 modules/ddl）：取对象的创建语句只读高亮显示；复制、在控制台打开、刷新</summary>
internal sealed class DdlTab : TabPage
{
    public override string Kind => "ddl";
    public override string Icon => "code";
    public string ObjectKind = "table";
    public string Name = "";
    private SqlEditor editor = null!;
    private readonly Border body = new();
    private ConnInfo? conn;

    protected override FrameworkElement Build()
    {
        editor = new SqlEditor("") { Server = ServerId, ConnectionId = ConnectionId, Db = Db, Catalog = Catalog };
        editor.Editor.IsReadOnly = true;
        var bar = K.Row(4,
            K.Icon("code", 15, TK.Text2), K.Semi(Name, 12.5), K.Faint(L.TOr("ddl.kinds." + ObjectKind, "common.unknown"), 11.5), K.Spacer(),
            K.ToolButton(L.T("common.copy"), "copy", () => { if (Clipboard2.SetText(editor.Text)) Toast.Success(L.T("common.copied")); }),
            K.ToolButton(L.T("ddl.openInConsole"), "terminal", () => { if (conn != null) MainWindow.OpenConsole(conn, Db, Catalog, editor.Text); }),
            K.IconButton("refresh", L.T("common.refresh"), () => Ui.Run(Load)));
        bar.Margin = new Thickness(10, 4, 8, 4);
        body.Child = editor;
        var root = new Grid();
        root.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        root.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        root.Children.Add(K.Box(bar, TK.Bg, 0, TK.Border, null, new Thickness(0, 0, 0, 1)));
        Grid.SetRow(body, 1);
        root.Children.Add(body);
        Ui.Run(Load);
        return root;
    }

    private async Task Load()
    {
        conn = await AppState.FindConn(ServerId, ConnectionId);
        if (conn == null)
        {
            body.Child = K.Margin(K.Error(L.T("ddl.connMissing")), 16);
            return;
        }
        editor.QueryLanguage = conn.Language;
        try
        {
            var q = Json.O("db", Db, "kind", ObjectKind, "name", Name);
            if (Catalog.Length > 0) q["catalog"] = Catalog;
            var r = await Core.Get(ServerId, $"/connections/{ConnectionId}/ddl", q);
            var ddl = r.Str("ddl");
            editor.Editor.IsReadOnly = false;
            editor.Text = ddl.Length > 0 ? ddl : "";
            editor.Editor.IsReadOnly = true;
            body.Child = ddl.Length > 0 ? editor : K.Margin(K.Faint(L.T("ddl.empty")), 16);
        }
        catch (Exception e) { body.Child = K.Margin(K.Error(Errors.Text(e)), 16); }
    }

    public override JObj Persist()
    {
        var o = base.Persist();
        o["object_kind"] = ObjectKind;
        o["name"] = Name;
        return o;
    }

    public override void Restore(JObj o)
    {
        ObjectKind = o.Str("object_kind", "table");
        Name = o.Str("name");
    }

    public override JObj ReadState(int maxRows)
    {
        var st = base.ReadState(maxRows);
        st["table"] = Name;
        return st;
    }
}
