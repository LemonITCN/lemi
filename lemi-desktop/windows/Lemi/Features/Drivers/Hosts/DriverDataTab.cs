using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;

namespace Lemi;

/// <summary>
/// 数据视图标签（网页版 table 标签里的 dataView）：承载驱动登记的数据视图（例如 Redis 键视图：Table 为键名，Db 为逻辑库号）。
/// 每个对象一个标签（Key 去重），重启后恢复；驱动视图改了没提交时设 Dirty，关闭前确认。恢复时驱动已经没有数据视图（驱动界面没登记上）
/// 就在标签里放通用的表格页。
/// </summary>
internal sealed class DriverDataTab : TabPage
{
    public override string Kind => "dataview";
    public override string Icon => NavRules.ModelOf(Conn) == "keyvalue" ? "key" : "table";
    public string Table = "";
    private readonly Border host = new();
    private TableTab? fallback;
    private DataViewContext? ctx;

    /// <summary>视图里当前的对象名：驱动视图改名后（例如 Redis 键改名）写回 ctx.Table，保存和读状态都以它为准</summary>
    private string Current => ctx?.Table is { Length: > 0 } t ? t : Table;

    public override string ObjectName => Current;

    public static string KeyOf(ConnInfo c, string catalog, string db, string table) => $"dataview:{c.Server.Id}:{c.Id}:{catalog}:{db}:{table}";

    protected override FrameworkElement Build()
    {
        host.Child = K.Center(K.Spin(16));
        Ui.Run(Init);
        return host;
    }

    private async Task Init()
    {
        var conn = await AppState.FindConn(ServerId, ConnectionId);
        if (conn == null)
        {
            host.Child = K.Margin(K.Error(L.T("ddl.connMissing")), 16);
            return;
        }
        await AppState.Drivers(ServerId);
        Changed.Notify();
        if (DriverUi.For(conn)?.DataView is { } view)
        {
            try
            {
                ctx = new DataViewContext { Conn = conn, Catalog = Catalog, Db = Db, Table = Table, Tab = this };
                host.Child = view(ctx);
                return;
            }
            catch (Exception e)
            {
                ctx = null;
                Log.Error("驱动数据视图出错：" + e);
                Toast.Error(e);
            }
        }
        // 没有驱动的视图：用通用表格页
        var t = new TableTab
        {
            ServerId = ServerId, WorkspaceId = WorkspaceId, ConnectionId = ConnectionId, Catalog = Catalog, Db = Db, Table = Table, Title = Title,
        };
        t.Changed.Watch(this, () => Dirty = t.Dirty);
        fallback = t;
        host.Child = t.View;
    }

    public override JObj Persist()
    {
        var o = base.Persist();
        o["table"] = Current;
        return o;
    }

    public override void Restore(JObj o) => Table = o.Str("table");

    public override string? Pending => fallback != null ? fallback.Pending : Dirty ? L.T("shell.unsaved") : null;

    public override bool ConfirmClose() =>
        fallback?.ConfirmClose() ?? (!Dirty || Dialogs.Confirm(L.T("table.discardTitle"), L.T("reports.discardConfirm"), L.T("reports.discard"), true));

    public override void OnKey(KeyEventArgs e) => fallback?.OnKey(e);

    public override void OnClosed() => fallback?.OnClosed();

    public override JObj ReadState(int maxRows)
    {
        var st = fallback?.ReadState(maxRows) ?? base.ReadState(maxRows);
        st["tab_id"] = Id;
        st["kind"] = Kind;
        st["table"] = Current;
        return st;
    }
}
