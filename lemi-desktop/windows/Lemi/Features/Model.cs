using System.IO;
using System.Text;

namespace Lemi;

/// <summary>一台 Lemi 服务器（本机内核或远程，docs/desktop.md §3、§4.4 Server）</summary>
internal sealed class ServerInfo
{
    public string Id = "", Kind = "", Name = "", Url = "", Color = "", State = "", Error = "", Version = "";
    public JObj User = new(), Bootstrap = new(), Service = new(), Raw = new();

    public bool IsLocal => Kind == "local" || Id == "local";
    public bool Connected => State == "connected";
    public bool IsAdmin => User.Bool("is_admin") || User.Str("role") == "admin" || BootUser.Str("role") == "admin";
    public JObj BootUser => Bootstrap.ObjOrEmpty("user");
    public bool TotpEnabled => BootUser.Bool("totp_enabled");
    public string Username => BootUser.Str("username", User.Str("username"));
    public string DisplayName => BootUser.Str("display_name", User.Str("display_name", Username));
    public JObj System => Bootstrap.ObjOrEmpty("system");
    public bool AiConfigured => Bootstrap.Obj("ai")?.Bool("configured", true) ?? true;

    public List<WorkspaceInfo> Workspaces = new();

    public static ServerInfo From(JObj o)
    {
        var s = new ServerInfo();
        s.Update(o);
        return s;
    }

    public void Update(JObj o)
    {
        Raw = o;
        Id = o.Str("id");
        Kind = o.Str("kind", Id == "local" ? "local" : "remote");
        Name = o.Str("name");
        Url = o.Str("url");
        Color = o.Str("color");
        State = o.Str("state");
        Error = o.Str("error");
        Version = o.Str("version");
        User = o.ObjOrEmpty("user");
        Bootstrap = o.ObjOrEmpty("bootstrap");
        Service = o.ObjOrEmpty("service");
        var list = new List<WorkspaceInfo>();
        foreach (var w in Bootstrap.ArrOrEmpty("workspaces").Objs())
        {
            var old = Workspaces.FirstOrDefault(x => x.Id == w.Str("id"));
            var ws = old ?? new WorkspaceInfo { Server = this };
            ws.Id = w.Str("id");
            ws.Name = w.Str("name");
            ws.Description = w.Str("description");
            ws.MyRole = w.Str("my_role");
            list.Add(ws);
        }
        Workspaces = list;
    }

    public string DisplayLabel => Name.Length > 0 ? Name : IsLocal ? L.T("win.server.local") : Url;
}

/// <summary>工作空间（spec §4.2）</summary>
internal sealed class WorkspaceInfo
{
    public ServerInfo Server = null!;
    public string Id = "", Name = "", Description = "", MyRole = "";

    public string Key => Server.Id + "/" + Id;

    private static int Rank(string r) => r switch { "viewer" => 1, "member" => 2, "admin" => 3, "owner" => 4, _ => 0 };

    /// <summary>当前用户在空间里至少是某个角色（实例管理员没有加入时按 admin 计，同网页版）</summary>
    public bool AtLeast(string role)
    {
        var mine = MyRole.Length > 0 ? MyRole : Server.IsAdmin ? "admin" : "";
        return Rank(mine) >= Rank(role);
    }
}

/// <summary>驱动描述（spec §6.1 Info + docs/drivers.md §2 扩展）</summary>
internal sealed class DriverInfo
{
    public string Id = "", Name = "", Category = "", Model = "", QueryLanguage = "";
    public int DefaultPort;
    public bool FileBased, Network;
    public List<FormField> Form = new();
    public HashSet<string> Capabilities = new();
    public JObj Console = new(), Levels = new(), LevelsEn = new(), Raw = new();

    public bool Has(string cap) => Capabilities.Contains(cap);
    public string Language => Console.Str("language", QueryLanguage.Length > 0 ? QueryLanguage : "sql:" + Id);
    public bool IsSql => Language.StartsWith("sql", StringComparison.Ordinal);
    public bool SupportsExplain => Console.Has("explain") ? Console.Bool("explain") : IsSql;
    public bool SupportsTransactions => Console.Has("transactions") ? Console.Bool("transactions") : IsSql;
    public string LevelName(string level) => (L.IsZh ? Levels : LevelsEn).Str(level, Levels.Str(level));

    public static DriverInfo From(JObj o)
    {
        var d = new DriverInfo
        {
            Raw = o, Id = o.Str("id"), Name = o.Str("name"), Category = o.Str("category"), Model = o.Str("model", o.Str("category", "relational")),
            QueryLanguage = o.Str("query_language"), DefaultPort = o.Int("default_port"), FileBased = o.Bool("file_based"), Network = o.Bool("network"),
            Console = o.ObjOrEmpty("console"), Levels = o.ObjOrEmpty("levels"), LevelsEn = o.ObjOrEmpty("levels_en"),
        };
        foreach (var c in o.Strs("capabilities")) d.Capabilities.Add(c);
        foreach (var f in o.ArrOrEmpty("form").Objs()) d.Form.Add(FormField.From(f));
        return d;
    }
}

/// <summary>表单字段（驱动连接表单、存储目标、通知渠道共用）</summary>
internal sealed class FormField
{
    public string Key = "", Label = "", LabelEn = "", Type = "text", Group = "", Placeholder = "", Help = "", HelpEn = "";
    public bool Required, Secret;
    public object? Default;
    public List<(string Value, string Label)> Options = new();
    public Dictionary<string, List<string>> ShowIf = new();
    public JObj Raw = new();

    public string DisplayLabel => !L.IsZh && LabelEn.Length > 0 ? LabelEn : Label;
    public string DisplayHelp => !L.IsZh && HelpEn.Length > 0 ? HelpEn : Help;

    public static FormField From(JObj o)
    {
        var f = new FormField
        {
            Raw = o, Key = o.Str("key"), Label = o.Str("label", o.Str("key")), LabelEn = o.Str("label_en"), Type = o.Str("type", "text"), Group = o.Str("group"),
            Placeholder = o.Str("placeholder"), Help = o.Str("help"), HelpEn = o.Str("help_en"), Required = o.Bool("required"), Secret = o.Bool("secret"), Default = o["default"],
        };
        foreach (var opt in o.ArrOrEmpty("options"))
        {
            if (opt is JObj oo) f.Options.Add((oo.Str("value"), !L.IsZh && oo.Str("label_en").Length > 0 ? oo.Str("label_en") : oo.Str("label", oo.Str("value"))));
            else f.Options.Add((Json.AsString(opt), Json.AsString(opt)));
        }
        if (o.Obj("show_if") is { } si)
            foreach (var kv in si) f.ShowIf[kv.Key] = kv.Value is JArr a ? a.Strs() : new List<string> { Json.AsString(kv.Value) };
        return f;
    }
}

/// <summary>数据库连接（spec §7；接口 /workspaces/{ws}/connections 的一项）</summary>
internal sealed class ConnInfo
{
    public ServerInfo Server = null!;
    public string WorkspaceId = "", Id = "", Name = "", Driver = "", Color = "", Folder = "", Env = "", AiLevel = "", Notes = "", Access = "";
    public bool ReadOnly;
    public List<string> AiAllow = new(), SecretsSet = new();
    public JObj Params = new(), Network = new(), Raw = new();

    public bool IsProd => Env == "prod";
    public bool CanWrite => !ReadOnly && Access != "read";
    public bool CanManage => Access == "manage";
    public DriverInfo? DriverInfo => AppState.Driver(Server.Id, Driver);
    public string Language => DriverInfo?.Language ?? (Driver == "sqlite" ? "sql:sqlite" : "sql:" + Driver);
    public string DefaultDb => Driver == "sqlite" ? "main" : Params.Str("database");

    public static ConnInfo From(ServerInfo s, string ws, JObj o) => new()
    {
        Server = s, WorkspaceId = o.Str("workspace_id", ws), Raw = o, Id = o.Str("id"), Name = o.Str("name"), Driver = o.Str("driver"), Color = o.Str("color"),
        Folder = o.Str("folder"), Env = o.Str("env"), AiLevel = o.Str("ai_level"), Notes = o.Str("notes"), Access = o.Str("access", "read"),
        ReadOnly = o.Bool("read_only"), AiAllow = o.Strs("ai_allow"), SecretsSet = o.Strs("secrets_set"),
        Params = o.ObjOrEmpty("params"), Network = o.ObjOrEmpty("network"),
    };
}

/// <summary>一个工作空间的连接清单</summary>
internal sealed class WsConns
{
    public List<ConnInfo> List = new();
    public List<string> Folders = new();
    public string? Error;
}

/// <summary>
/// 客户端的全局状态：服务器清单、各空间的连接与驱动缓存、健康状态。界面各处共用；变化经 Observable 通知。
/// </summary>
internal static class AppState
{
    public static readonly List<ServerInfo> Servers = new();
    public static readonly Observable ServersChanged = new();
    public static readonly Observable ConnsChanged = new();
    public static readonly Observable HealthChanged = new();
    public static JObj Service = new();
    public static readonly Observable ServiceChanged = new();

    private static readonly Dictionary<string, List<DriverInfo>> DriverCache = new();
    private static readonly Dictionary<string, Task<List<DriverInfo>>> DriverLoads = new();
    private static readonly Dictionary<string, WsConns> ConnCache = new();
    private static readonly Dictionary<string, Task<WsConns>> ConnLoads = new();
    /// <summary>连接 ID → 健康状态（up / down / partial / unknown）</summary>
    public static readonly Dictionary<string, string> Health = new();

    public static ServerInfo? Server(string id) => Servers.FirstOrDefault(s => s.Id == id);
    public static ServerInfo? Local => Server("local") ?? Servers.FirstOrDefault(s => s.IsLocal);
    public static WorkspaceInfo? Workspace(string server, string ws) => Server(server)?.Workspaces.FirstOrDefault(w => w.Id == ws);

    public static void SetServers(JArr list)
    {
        var seen = new HashSet<string>();
        foreach (var o in list.Objs())
        {
            var id = o.Str("id");
            seen.Add(id);
            var s = Server(id);
            if (s == null) Servers.Add(ServerInfo.From(o));
            else s.Update(o);
        }
        Servers.RemoveAll(s => !seen.Contains(s.Id));
        // 本机永远第一个，其余按核心给的顺序
        var local = Local;
        if (local != null && Servers.IndexOf(local) > 0)
        {
            Servers.Remove(local);
            Servers.Insert(0, local);
        }
        ServersChanged.Notify();
    }

    public static async Task RefreshServers()
    {
        var r = await Core.Obj("servers.list");
        SetServers(r.ArrOrEmpty("servers"));
    }

    /// <summary>server.state 事件：更新状态；状态变了重新取一遍清单（拿到新的 bootstrap）</summary>
    public static void OnServerState(JObj p)
    {
        var s = Server(p.Str("server"));
        if (s == null)
        {
            Ui.Run(RefreshServers);
            return;
        }
        var changed = s.State != p.Str("state");
        s.State = p.Str("state", s.State);
        s.Error = p.Str("error");
        if (p.Obj("user") is { } u) s.User = u;
        ServersChanged.Notify();
        if (changed) Ui.Run(RefreshServers);
        if (changed && s.State == "connected") InvalidateServer(s.Id);
    }

    // ---------- 驱动 ----------

    public static Task<List<DriverInfo>> Drivers(string server)
    {
        if (DriverCache.TryGetValue(server, out var d)) return Task.FromResult(d);
        if (DriverLoads.TryGetValue(server, out var t)) return t;
        t = LoadDrivers(server);
        DriverLoads[server] = t;
        return t;
    }

    private static async Task<List<DriverInfo>> LoadDrivers(string server)
    {
        try
        {
            var r = await Core.Get(server, "/drivers");
            var list = r.ArrOrEmpty("drivers").Objs().Select(DriverInfo.From).ToList();
            DriverCache[server] = list;
            return list;
        }
        finally { DriverLoads.Remove(server); }
    }

    public static DriverInfo? Driver(string server, string id) => DriverCache.TryGetValue(server, out var d) ? d.FirstOrDefault(x => x.Id == id) : null;

    // ---------- 连接 ----------

    public static WsConns? CachedConns(string server, string ws) => ConnCache.TryGetValue(server + "/" + ws, out var c) ? c : null;

    public static Task<WsConns> Connections(string server, string ws, bool force = false)
    {
        var key = server + "/" + ws;
        if (!force && ConnCache.TryGetValue(key, out var c)) return Task.FromResult(c);
        if (ConnLoads.TryGetValue(key, out var t)) return t;
        t = LoadConns(server, ws, key);
        ConnLoads[key] = t;
        return t;
    }

    private static async Task<WsConns> LoadConns(string server, string ws, string key)
    {
        try
        {
            var s = Server(server) ?? throw new CoreError("server_unknown", server);
            await Drivers(server);
            var r = await Core.Get(server, $"/workspaces/{ws}/connections");
            var wc = new WsConns
            {
                List = r.ArrOrEmpty("connections").Objs().Select(o => ConnInfo.From(s, ws, o)).ToList(),
                Folders = r.Strs("folders"),
            };
            ConnCache[key] = wc;
            ConnsChanged.Notify();
            Ui.Run(() => LoadHealth(server, ws));
            return wc;
        }
        finally { ConnLoads.Remove(key); }
    }

    public static void InvalidateConns(string server, string ws)
    {
        ConnCache.Remove(server + "/" + ws);
        ConnsChanged.Notify();
    }

    public static void InvalidateServer(string server)
    {
        foreach (var k in ConnCache.Keys.Where(k => k.StartsWith(server + "/", StringComparison.Ordinal)).ToList()) ConnCache.Remove(k);
        DriverCache.Remove(server);
        ConnsChanged.Notify();
    }

    public static ConnInfo? Conn(string server, string connId)
    {
        foreach (var kv in ConnCache)
        {
            if (!kv.Key.StartsWith(server + "/", StringComparison.Ordinal)) continue;
            var c = kv.Value.List.FirstOrDefault(x => x.Id == connId);
            if (c != null) return c;
        }
        return null;
    }

    /// <summary>找连接（缓存里没有时把这台服务器各空间的连接都取一遍）</summary>
    public static async Task<ConnInfo?> FindConn(string server, string connId)
    {
        var c = Conn(server, connId);
        if (c != null) return c;
        var s = Server(server);
        if (s == null) return null;
        foreach (var ws in s.Workspaces)
        {
            try
            {
                var list = await Connections(server, ws.Id);
                c = list.List.FirstOrDefault(x => x.Id == connId);
                if (c != null) return c;
            }
            catch { }
        }
        return null;
    }

    // ---------- 健康状态 ----------

    private static async Task LoadHealth(string server, string ws)
    {
        try
        {
            var r = await Core.Get(server, $"/workspaces/{ws}/health");
            foreach (var o in r.ArrOrEmpty("connections").Objs())
            {
                var id = o.Str("connection_id", o.Str("id"));
                var st = o.Str("status", o.ObjOrEmpty("state").Str("status"));
                if (id.Length > 0 && st.Length > 0) Health[id] = st;
            }
            HealthChanged.Notify();
        }
        catch { }
    }

    /// <summary>server.event：服务器 WebSocket 上的消息（health 等）</summary>
    public static void OnServerEvent(JObj p)
    {
        var d = p.ObjOrEmpty("d");
        switch (p.Str("t"))
        {
            case "health":
                var id = d.Str("connection_id");
                if (id.Length > 0)
                {
                    Health[id] = d.Str("status");
                    HealthChanged.Notify();
                }
                break;
        }
    }
}

/// <summary>客户端设置（§9.6，core.settings）：读写都经核心，存在 client.json</summary>
internal static class Settings
{
    public static JObj Data = new();
    public static readonly Observable Changed = new();

    public static void Load(JObj? s)
    {
        Data = s ?? new JObj();
        Changed.Notify();
    }

    public static string Lang => Data.Str("lang");
    public static string ThemeMode => Data.Str("theme", "system");
    public static double Zoom => Math.Max(0.67, Math.Min(2, Data.Num("zoom", 1) <= 0 ? 1 : Data.Num("zoom", 1)));
    public static JObj Editor => Data.ObjOrEmpty("editor");
    public static JObj Grid => Data.ObjOrEmpty("grid");
    public static string CloseAction => Data.Str("close_action");
    public static bool ConfirmQuit => Data.Bool("confirm_quit", true);
    public static bool RestoreTabs => Data.Bool("restore_tabs", true);

    public static double EditorFontSize => Editor.Num("font_size", 13);
    public static string EditorFont => Editor.Str("font");
    public static int TabSize => Editor.Int("tab_size", 4);
    public static bool WordWrap => Editor.Bool("word_wrap");
    public static bool LineNumbers => Editor.Bool("line_numbers", true);
    public static double GridFontSize => Grid.Num("font_size", 12);
    public static double RowHeight => Math.Max(18, Grid.Num("row_height", 23));
    public static int PageSize => Grid.Int("page_size", 500) is var n && n > 0 ? n : 500;
    public static string NullText => Grid.Str("null_text", "NULL");

    /// <summary>改部分字段（嵌套对象按键合并），核心保存并返回完整设置</summary>
    public static async Task Set(JObj patch)
    {
        Merge(Data, patch);
        Changed.Notify();
        try
        {
            var r = await Core.Obj("core.settings.set", patch);
            if (r.Count > 0) Data = r.Obj("settings") ?? r;
            Changed.Notify();
        }
        catch (Exception e)
        {
            Log.Error("保存客户端设置失败：" + e.Message);
            throw;
        }
    }

    private static void Merge(JObj target, JObj patch)
    {
        foreach (var kv in patch)
        {
            if (kv.Value is JObj child && target.Obj(kv.Key) is { } existing) Merge(existing, child);
            else target[kv.Key] = Json.Clone(kv.Value);
        }
    }
}

/// <summary>
/// 只与 Windows 界面有关的状态（窗口位置、面板宽度、ER 图布局、各服务器与空间打开的标签）：
/// 存在数据目录的 ui-windows.json，核心不读它；删掉它只会让界面回到默认布局。
/// </summary>
internal static class UiState
{
    public static JObj Data = new();
    private static string? path;
    private static bool dirty;

    public static void Load(string dataDir)
    {
        try
        {
            Directory.CreateDirectory(dataDir);
            path = IOPath.Combine(dataDir, "ui-windows.json");
            if (File.Exists(path) && Json.Parse(File.ReadAllText(path, Encoding.UTF8)) is JObj o) Data = o;
        }
        catch (Exception e) { Log.Error("读取界面状态失败：" + e.Message); }
    }

    public static JObj Section(string name)
    {
        if (Data.Obj(name) is { } o) return o;
        var n = new JObj();
        Data[name] = n;
        return n;
    }

    public static void Changed()
    {
        if (dirty) return;
        dirty = true;
        Ui.After(800, Save);
    }

    public static void Save()
    {
        dirty = false;
        if (path == null) return;
        try
        {
            var tmp = path + ".tmp";
            File.WriteAllText(tmp, Json.Pretty(Data), new UTF8Encoding(false));
            if (File.Exists(path)) File.Replace(tmp, path, null);
            else File.Move(tmp, path);
        }
        catch (Exception e) { Log.Error("保存界面状态失败：" + e.Message); }
    }
}
