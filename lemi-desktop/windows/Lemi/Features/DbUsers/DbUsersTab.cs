using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;

namespace Lemi;

/// <summary>
/// 账号与权限标签（网页版 dbusers/AccountsTab.vue）：每个连接一个。MySQL 用专门页面（/users、/users/sql），
/// 其他有账号能力的驱动按 GET /accounts 的元数据通用渲染（/accounts、/accounts/detail、/accounts/plan）。
/// 连接还没取到时显示加载中，取不到显示「连接不存在」。
/// </summary>
internal sealed class DbUsersTab : TabPage
{
    /// <summary>标签里的页面（MySQL 专门页、通用页）</summary>
    internal interface IPage
    {
        /// <summary>重新取账号列表与选中账号的详情（F5、工具栏刷新）</summary>
        void Reload();
    }

    public override string Kind => "dbusers";
    public override string Icon => "users";

    /// <summary>选中的账号（MySQL 为 user@host，通用页为键列的 JSON），随标签保存</summary>
    public string Selected = "";
    private readonly Border host = new();
    private IPage? page;
    private ConnInfo? found;

    /// <summary>当前的连接（连接设置改了以后取到新的权限、只读标记）</summary>
    public ConnInfo? CurrentConn => AppState.Conn(ServerId, ConnectionId) ?? found;

    protected override FrameworkElement Build()
    {
        host.Child = DbUsersUi.State(null, L.T("common.loading"));
        Ui.Run(Init);
        return host;
    }

    private async Task Init()
    {
        try { found = await AppState.FindConn(ServerId, ConnectionId); }
        catch (Exception e) { Log.Error("取连接失败：" + e.Message); }
        if (found == null)
        {
            host.Child = DbUsersUi.State("plug", L.T("dbusers.connMissing"));
            return;
        }
        try { await AppState.Drivers(ServerId); }
        catch (Exception e) { Log.Error("取驱动失败：" + e.Message); }
        if (Title.Length == 0) SetTitle($"{found.Name} · {L.T("dbusers.title")}");
        FrameworkElement view = found.Driver == "mysql" ? new DbUsersMySqlView(this) : new DbUsersGenericView(this);
        page = (IPage)view;
        host.Child = view;
    }

    /// <summary>选中的账号变了：随标签保存</summary>
    public void SetSelected(string key)
    {
        if (Selected == key) return;
        Selected = key;
        Workbench.Current?.Persist();
    }

    public override JObj Persist()
    {
        var o = base.Persist();
        o["selected"] = Selected;
        return o;
    }

    public override void Restore(JObj o) => Selected = o.Str("selected");

    public override void OnKey(KeyEventArgs e)
    {
        if (e.Key == System.Windows.Input.Key.F5 && Keyboard.Modifiers == ModifierKeys.None && page != null)
        {
            e.Handled = true;
            page.Reload();
        }
    }
}
