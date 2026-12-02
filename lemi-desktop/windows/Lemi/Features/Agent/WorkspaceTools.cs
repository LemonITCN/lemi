using System.Text.RegularExpressions;

namespace Lemi;

/// <summary>
/// 智能体操作主工作区的四个「浏览器端」工具（spec §16.5.1、§24.6）：服务器经 WebSocket 发 client_call，核心以 server.event 转给界面，
/// 界面在主工作区执行后用 client_result 回传。权限与档位由服务端先判定；visible_connections 之外的连接一律拒绝。
/// 业务错误放在 result.error，不抛异常（同网页版）。
/// </summary>
internal static class WorkspaceTools
{
    private const int SampleRows = 20, MaxRows = 100;

    public static void Install()
    {
        Core.On("server.event", p =>
        {
            if (p.Str("t") != "client_call") return;
            var server = p.Str("server");
            var d = p.ObjOrEmpty("d");
            Ui.Run(() => Handle(server, d));
        });
    }

    private sealed class ToolError : Exception
    {
        public ToolError(string m) : base(m) { }
    }

    private static async Task Handle(string server, JObj d)
    {
        var id = d.Str("id");
        var tool = d.Str("tool");
        var args = d.ObjOrEmpty("args");
        JObj reply;
        try
        {
            JObj result;
            try
            {
                result = tool switch
                {
                    "workspace_open_table" => await OpenTable(server, args),
                    "workspace_run_sql" => await RunSql(server, args),
                    "workspace_update_view" => await UpdateView(server, args),
                    "workspace_read_view" => ReadView(server, args),
                    _ => throw new NotSupportedException(L.T("win.ai.unknownTool", "tool", tool)),
                };
            }
            catch (NotSupportedException) { throw; }
            catch (Exception e) { result = Json.O("error", e is CoreError ce ? Errors.Text(ce) : e.Message); }
            reply = Json.O("server", server, "id", id, "result", result);
        }
        catch (Exception e)
        {
            reply = Json.O("server", server, "id", id, "error", e.Message);
        }
        try { await Core.Call("client_result", reply); }
        catch (Exception e) { Log.Error("client_result 回传失败：" + e.Message); }
    }

    private static void CheckVisible(string connId, JObj a)
    {
        if (a.Arr("visible_connections") is { } vis && (connId.Length == 0 || !vis.Strs().Contains(connId))) throw new ToolError(L.T("wstools.notVisible"));
    }

    private static async Task<ConnInfo> ConnOf(string server, string id, JObj a)
    {
        CheckVisible(id, a);
        return await AppState.FindConn(server, id) ?? throw new ToolError(L.T("wstools.noConn", "id", id));
    }

    // ---------- workspace_open_table ----------

    private static async Task<JObj> OpenTable(string server, JObj a)
    {
        if (a.Str("connection_id").Length == 0 || a.Str("table").Length == 0) throw new ToolError(L.T("wstools.badArgs"));
        var c = await ConnOf(server, a.Str("connection_id"), a);
        var db = a.Str("db").Length > 0 ? a.Str("db") : c.Driver == "sqlite" ? "main" : c.DefaultDb;
        var catalog = a.Str("catalog");
        var cols = a.Arr("columns")?.Strs();
        var key = $"table:{c.Server.Id}:{c.Id}:{catalog}:{db}:{a.Str("table")}";
        var wb = Workbench.Current!;
        if (wb.Find(key) is TableTab ex && ex.HasView)
        {
            wb.Activate(ex);
            ex.FromAI = true;
            var changing = a.Has("where") && a.Str("where") != ex.Where || a.Has("order_by") && a.Str("order_by") != ex.OrderBy;
            var pending = ex.ReadState(1).Int("pending_changes");
            if (changing && pending > 0) throw new ToolError(L.T("wstools.pending", "n", pending));
            if (changing) await ex.Update(a.Has("where") ? a.Str("where") : null, a.Has("order_by") ? a.Str("order_by") : null, null);
            else await WithTimeout(ex.Loaded);
            ex.Changed.Notify();
            return ex.Summary(cols);
        }
        var tab = MainWindow.OpenTable(c, db, a.Str("table"), catalog, a.Has("where") ? a.Str("where") : null, a.Has("order_by") ? a.Str("order_by") : null, true, cols);
        _ = tab.View;
        await WithTimeout(tab.Loaded);
        return tab.Summary(cols);
    }

    private static async Task WithTimeout(Task t, int ms = 60000)
    {
        if (await Task.WhenAny(t, Task.Delay(ms)) != t) throw new ToolError(L.T("wstools.timeout"));
        await t;
    }

    // ---------- workspace_run_sql ----------

    private static async Task<JObj> RunSql(string server, JObj a)
    {
        var sql = a.Str("sql");
        if (a.Str("connection_id").Length == 0 || sql.Trim().Length == 0) throw new ToolError(L.T("wstools.badArgs"));
        var c = await ConnOf(server, a.Str("connection_id"), a);
        var sp = await Core.Obj("lang.split", Json.O("language", c.Language, "text", sql));
        var stmts = sp.ArrOrEmpty("statements").Objs().Select(s => s.Str("text")).ToList();
        if (stmts.Count == 0) throw new ToolError(L.T("wstools.badArgs"));
        // 写语句：服务端按档位审批过的带 approved:true；否则请用户在这里确认（宁可把只读误判成写入）
        var writes = stmts.Where(s => !IsReadOnly(s, c.Language)).ToList();
        if (writes.Count > 0 && !(a.Bool("approved") || a.Bool("confirmed")))
        {
            var preview = string.Join(";\n", writes);
            if (preview.Length > 800) preview = preview.Substring(0, 800) + "…";
            var ok = Dialogs.Confirm(L.T(c.IsProd ? "wstools.confirmProdTitle" : "wstools.confirmTitle", "name", c.Name),
                L.T("wstools.confirmHint", "n", writes.Count) + "\n\n" + preview, L.T("wstools.run"), true);
            if (!ok) throw new ToolError(L.T("wstools.rejected"));
        }
        var db = a.Str("db").Length > 0 ? a.Str("db") : c.DefaultDb;
        var tab = MainWindow.OpenConsole(c, db, a.Str("catalog"), sql, title: a.Str("title").Length > 0 ? a.Str("title") : null, fromAI: true);
        _ = tab.View;
        var r = await tab.RunForAgent(sql);
        return Json.O("tab_id", tab.Id, "title", tab.Title, "connection_id", c.Id, "db", r.Str("db", db), "in_tx", r.Bool("in_tx"), "results", r["results"]);
    }

    private static readonly HashSet<string> ReadKeywords = new() { "select", "show", "describe", "desc", "explain", "values", "table", "use", "help" };
    private static readonly Regex WriteInWith = new(@"\b(insert|update|delete|replace|merge)\b", RegexOptions.IgnoreCase);
    private static readonly Regex RiskySelect = new(@"\binto\s+(outfile|dumpfile|@)|\bfor\s+update\b|\block\s+in\s+share\s+mode\b", RegexOptions.IgnoreCase);
    private static readonly HashSet<string> ReadPragmas = new()
    {
        "table_info", "table_xinfo", "table_list", "index_list", "index_info", "index_xinfo", "foreign_key_list", "foreign_key_check", "integrity_check", "quick_check",
        "compile_options", "database_list", "collation_list", "function_list", "module_list", "pragma_list", "page_count", "page_size", "freelist_count", "encoding",
        "user_version", "schema_version", "journal_mode", "foreign_keys", "application_id", "data_version",
    };

    /// <summary>粗分一条语句是不是只读（只用于确认提示；真正的只读在数据库会话层强制）。非 SQL 语言一律按写入确认。</summary>
    public static bool IsReadOnly(string sql, string language)
    {
        if (!language.StartsWith("sql", StringComparison.Ordinal)) return false;
        var s = sql;
        while (true)
        {
            var t = s.TrimStart();
            if (t.StartsWith("--", StringComparison.Ordinal) || t.StartsWith("#", StringComparison.Ordinal))
            {
                var i = t.IndexOf('\n');
                s = i < 0 ? "" : t.Substring(i + 1);
                continue;
            }
            if (t.StartsWith("/*", StringComparison.Ordinal) && !t.StartsWith("/*!", StringComparison.Ordinal))
            {
                var i = t.IndexOf("*/", StringComparison.Ordinal);
                s = i < 0 ? "" : t.Substring(i + 2);
                continue;
            }
            s = t;
            break;
        }
        var m = Regex.Match(s, "^[A-Za-z]+");
        if (!m.Success) return false;
        var kw = m.Value.ToLowerInvariant();
        if (kw == "with") return !WriteInWith.IsMatch(s) && !RiskySelect.IsMatch(s);
        if (kw == "select") return !RiskySelect.IsMatch(s);
        if (kw == "pragma")
        {
            var p = Regex.Match(s, @"^pragma\s+(?:\w+\.)?(\w+)", RegexOptions.IgnoreCase);
            return p.Success && ReadPragmas.Contains(p.Groups[1].Value.ToLowerInvariant()) && s.IndexOf('=') < 0;
        }
        return ReadKeywords.Contains(kw);
    }

    // ---------- workspace_update_view ----------

    private static async Task<JObj> UpdateView(string server, JObj a)
    {
        var wb = Workbench.Current!;
        var tab = a.Str("tab_id").Length > 0 ? wb.ById(a.Str("tab_id")) : wb.Active;
        if (tab == null) throw new ToolError(L.T("wstools.noTab"));
        CheckVisible(tab.ConnectionId, a);
        if (tab is not TableTab tt || tab.ServerId != server) throw new ToolError(L.T("wstools.notTable"));
        _ = tt.View;
        await WithTimeout(tt.Loaded);
        var st = tt.ReadState(1);
        var changing = a.Has("where") && a.Str("where") != tt.Where || a.Has("order_by") && a.Str("order_by") != tt.OrderBy;
        if (changing && st.Int("pending_changes") > 0) throw new ToolError(L.T("wstools.pending", "n", st.Int("pending_changes")));
        wb.Activate(tt);
        tt.FromAI = true;
        tt.Changed.Notify();
        var cols = a.Arr("columns")?.Strs();
        if (cols != null) tt.OnlyColumns = cols;
        int? row = a.Has("goto_row") ? a.Int("goto_row") : a.Has("scroll_to_row") ? a.Int("scroll_to_row") : null;
        // 行号按表格里显示的序号（从 1 开始，含翻页偏移）换算成当前页内的下标
        int? idx = row == null ? null : Math.Max(0, row.Value - 1 - st.Int("offset"));
        await tt.Update(changing && a.Has("where") ? a.Str("where") : null, changing && a.Has("order_by") ? a.Str("order_by") : null, idx);
        return tt.Summary(cols);
    }

    // ---------- workspace_read_view ----------

    private static JObj ReadView(string server, JObj a)
    {
        var wb = Workbench.Current!;
        var tab = a.Str("tab_id").Length > 0 ? wb.ById(a.Str("tab_id")) : wb.Active;
        if (tab == null) return Json.O("tab_id", null, "kind", null, "error", L.T("wstools.noTab"));
        var max = Math.Max(1, Math.Min(MaxRows, a.Int("max_rows", SampleRows)));
        if (a.Arr("visible_connections") is { } vis && tab.ConnectionId.Length > 0 && !vis.Strs().Contains(tab.ConnectionId) || tab.ServerId != server)
            return Json.O("tab_id", tab.Id, "kind", tab.Kind, "title", tab.Title, "error", L.T("wstools.notVisible"));
        return tab.ReadState(max);
    }
}
