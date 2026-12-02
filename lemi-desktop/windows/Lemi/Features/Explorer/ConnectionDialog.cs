using System.Windows;
using System.Windows.Controls;
using Microsoft.Win32;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 新建 / 编辑连接（网页版 modules/explorer/ConnectionDialog）：选数据库类型 → 常规（驱动 Info.form 通用渲染，含 SQLite 文件上传与白名单目录）、
/// SSL/TLS、SSH 隧道（首次连接确认主机指纹）、代理、AI 档位与库表白名单、高级（只读、备注）；测试连接后保存。
/// </summary>
internal sealed class ConnectionDialog : Dialog
{
    private readonly ServerInfo server;
    private readonly string ws;
    private readonly ConnInfo? conn;
    private DriverInfo? drv;
    private readonly JObj values;
    private readonly JObj ssh, proxy;
    private string name, color, folder, env, aiLevel, aiAllow, notes;
    private bool readOnly;
    private string tab = "general";
    private readonly Border host = new();
    private readonly HashSet<string> secretsSet;
    private JObj? hostKey;
    private readonly Btn back, test, save;
    private readonly TextBlock okText = K.Text("", 12, TK.Success, wrap: true);
    private List<string> folders = new();

    public static void Open(ServerInfo server, string ws, ConnInfo? conn, string folder = "")
    {
        var d = new ConnectionDialog(server, ws, conn, folder);
        d.ShowModal();
    }

    private ConnectionDialog(ServerInfo server, string ws, ConnInfo? conn, string initialFolder)
        : base(conn == null ? L.T("conn.newTitle") : L.T("conn.editTitle"), 700, 640, resizable: true)
    {
        this.server = server;
        this.ws = ws;
        this.conn = conn;
        values = conn?.Params.Clone() ?? new JObj();
        ssh = Json.O("enabled", false, "host", "", "port", 22, "user", "", "auth_type", "password", "password", "", "private_key", "", "passphrase", "", "host_key", "");
        if (conn?.Network.Obj("ssh") is { } s) foreach (var kv in s) ssh[kv.Key] = kv.Value;
        proxy = Json.O("type", "", "host", "", "port", 1080, "username", "", "password", "");
        if (conn?.Network.Obj("proxy") is { } p) foreach (var kv in p) proxy[kv.Key] = kv.Value;
        name = conn?.Name ?? "";
        color = conn?.Color ?? "";
        folder = conn?.Folder ?? initialFolder;
        env = conn?.Env ?? "";
        aiLevel = conn?.AiLevel is { Length: > 0 } l ? l : "read";
        aiAllow = string.Join("\n", conn?.AiAllow ?? new List<string>());
        notes = conn?.Notes ?? "";
        readOnly = conn?.ReadOnly ?? false;
        secretsSet = new HashSet<string>(conn?.SecretsSet ?? new List<string>());
        SetBody(host);
        Footer.Children.Insert(0, okText);
        okText.MaxWidth = 300;
        back = AddButton(L.T("common.back"), () => { drv = null; Render(); }, BtnKind.Ghost);
        test = AddButton(L.T("conn.test"), () => Ui.Run(Test), BtnKind.Secondary, "plug");
        save = AddButton(L.T("common.save"), () => Ui.Run(Save), BtnKind.Primary);
        Loaded += (_, _) => Ui.Run(async () =>
        {
            try
            {
                await AppState.Drivers(server.Id);
                if (conn != null) drv = AppState.Driver(server.Id, conn.Driver);
                folders = (await AppState.Connections(server.Id, ws)).Folders;
            }
            catch (Exception e) { ShowError(e); }
            Render();
        });
        Render();
    }

    private void Render()
    {
        back.Visibility = conn == null && drv != null ? Visibility.Visible : Visibility.Collapsed;
        test.Visibility = save.Visibility = drv != null ? Visibility.Visible : Visibility.Collapsed;
        if (drv == null)
        {
            host.Child = DriverPicker();
            return;
        }
        var tabs = new List<(string, string)> { ("general", L.T("conn.tabGeneral")) };
        if (drv.Form.Any(f => f.Group == "tls")) tabs.Add(("tls", "SSL / TLS"));
        if (drv.Network) { tabs.Add(("ssh", L.T("conn.tabSSH"))); tabs.Add(("proxy", L.T("conn.tabProxy"))); }
        tabs.Add(("ai", "AI"));
        tabs.Add(("advanced", L.T("common.advanced")));
        if (tabs.All(t => t.Item1 != tab)) tab = "general";
        var seg = new Segmented(tabs, tab);
        seg.Changed += t => { tab = t; Render(); };
        FrameworkElement body = tab switch
        {
            "tls" => new FormView(drv.Form, values, secretsSet, "tls", conn == null),
            "ssh" => SshPane(),
            "proxy" => ProxyPane(),
            "ai" => AiPane(),
            "advanced" => AdvancedPane(),
            _ => GeneralPane(),
        };
        var g = new Grid();
        g.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
        g.RowDefinitions.Add(new RowDefinition { Height = new GridLength(1, GridUnitType.Star) });
        g.Children.Add(K.Margin(K.Left(seg), 0, 0, 0, 12));
        var sv = K.Scroll(body);
        Grid.SetRow(sv, 1);
        g.Children.Add(sv);
        host.Child = g;
    }

    private FrameworkElement DriverPicker()
    {
        var task = AppState.Drivers(server.Id);
        var grid = new UniformGrid2(4);
        if (task.IsCompleted && !task.IsFaulted)
            foreach (var d in task.Result)
            {
                var dd = d;
                var b = new Btn
                {
                    Height = 86, Margin = new Thickness(0, 0, 10, 10), CornerRadius = new CornerRadius(8), BorderThickness = new Thickness(1), NormalKey = TK.Bg, BorderKey = TK.BorderStrong,
                    HoverKey = TK.AccentSoft, HoverBorderKey = TK.Accent,
                    Child = K.Center(K.Col(8, K.Center(K.Icon(IconSet.Has(d.Id) ? d.Id : d.FileBased ? "file" : "server", 26, TK.Text2)), K.Center(K.Text(d.Name, 12.5, TK.Text)))),
                };
                b.UpdateLook();
                b.Click += () => Choose(dd);
                grid.Children.Add(b);
            }
        else grid.Children.Add(K.Spin(18));
        return K.Col(12, K.Muted(L.T("conn.chooseType")), grid);
    }

    private void Choose(DriverInfo d)
    {
        drv = d;
        foreach (var f in d.Form)
            if (!values.Has(f.Key) && f.Default != null) values[f.Key] = Json.Clone(f.Default);
        if (name.Length == 0) name = d.Name.Split(' ')[0];
        tab = "general";
        Render();
    }

    private FrameworkElement GeneralPane()
    {
        var nameBox = new Field(name, "");
        nameBox.Changed += v => name = v;
        var form = new FormView(drv!.Form, values, secretsSet, "basic", conn == null) { Custom = f => f.Type == "sqlite_file" ? SqlitePicker(f) : null };
        var envBox = K.Combo(new[] { ("", L.T("common.none")), ("prod", L.T("explorer.env.prod")), ("test", L.T("explorer.env.test")), ("dev", L.T("explorer.env.dev")) }, env, v => env = v, 140);
        var folderBox = new ComboBox { IsEditable = true, Width = 220, HorizontalAlignment = HorizontalAlignment.Left, Text = folder };
        foreach (var f in folders) folderBox.Items.Add(f);
        folderBox.Text = folder;
        folderBox.AddHandler(System.Windows.Controls.Primitives.TextBoxBase.TextChangedEvent, new TextChangedEventHandler((_, _) => folder = folderBox.Text));
        folderBox.SelectionChanged += (_, _) => { if (folderBox.SelectedItem is string s) folder = s; };
        var colors = new[] { "", "#d44c47", "#d9730d", "#cb912f", "#448361", "#337ea9", "#9065b0", "#c14c8a" };
        var sw = new StackPanel { Orientation = Orientation.Horizontal };
        void Swatches()
        {
            sw.Children.Clear();
            foreach (var c in colors)
            {
                var cc = c;
                var b = new Btn { Width = 22, Height = 22, CornerRadius = new CornerRadius(11), Margin = new Thickness(0, 0, 8, 0), BorderThickness = new Thickness(2), NormalKey = null, HoverKey = null, PressedKey = null };
                if (c.Length > 0) b.Background = Theme.BrushOf(Colors2.Parse(c));
                else b.SetResourceReference(Border.BackgroundProperty, TK.Hover);
                b.SetResourceReference(Border.BorderBrushProperty, color == c ? TK.Text : TK.Border);
                b.Click += () => { color = cc; Swatches(); };
                sw.Children.Add(b);
            }
        }
        Swatches();
        return K.Col(0,
            K.FormRow(L.T("common.name"), nameBox),
            form,
            K.FormRow(L.T("conn.env"), K.Left(envBox), L.T("conn.envHelp")),
            K.FormRow(L.T("conn.folder"), folderBox),
            K.FormRow(L.T("conn.color"), sw));
    }

    /// <summary>
    /// SQLite 文件：本机内核还可以就地打开这台电脑上任意位置的文件（desktop.md §5.3，参数 file_mode=local_path + path，只给本机界面用）；
    /// 另外两种同网页版：已上传的文件（可上传新的）或实例管理员允许的服务器目录（spec §7.4）
    /// </summary>
    private FrameworkElement SqlitePicker(FormField f)
    {
        var localPath = Json.AsString(values["file_mode"]) == "local_path";
        var mode = localPath ? "local"
            : Json.AsString(values[f.Key]) is { Length: > 0 } cur && !cur.StartsWith("upload:", StringComparison.Ordinal) ? "server"
            : server.IsLocal && conn == null ? "local" : "upload";
        var modes = new List<(string, string)>();
        if (server.IsLocal) modes.Add(("local", L.T("client.local_file")));
        modes.Add(("upload", L.T("conn.sqliteUploaded")));
        modes.Add(("server", L.T("conn.sqliteServer")));
        var seg = new Segmented(modes, mode);
        var list = new StackPanel();
        var bar = new ProgressBar { Visibility = Visibility.Collapsed };
        var group = "sqlite" + Guid.NewGuid().ToString("N");
        void SetLocal(string path)
        {
            values["file_mode"] = "local_path";
            values["path"] = path;
            values[f.Key] = path;
        }
        void ClearLocal()
        {
            if (Json.AsString(values["file_mode"]) != "local_path") return;
            values.Remove("file_mode");
            values.Remove("path");
            values[f.Key] = "";
        }
        async Task Load()
        {
            list.Children.Clear();
            if (seg.Value == "local")
            {
                var path = new Field(Json.AsString(values["path"]), L.T("client.local_file_path"), mono: true);
                path.Changed += v => SetLocal(v.Trim());
                if (path.Text.Length > 0) SetLocal(path.Text.Trim());
                var browse = K.Button(L.T("win.form.browse"), () =>
                {
                    var dlg = new OpenFileDialog { Title = L.T("client.open_sqlite_title"), Filter = L.T("client.sqlite_filter") + "|*.sqlite;*.sqlite3;*.db;*.db3|" + L.T("client.all_files") + "|*.*", CheckFileExists = false };
                    if (dlg.ShowDialog() == true) path.Text = dlg.FileName;
                });
                list.Children.Add(K.Row(6, K.Grow(path), browse, K.Info(L.T("client.local_file_desc") + "\n\n" + L.T("conn.local_only_help"))));
                return;
            }
            ClearLocal();
            try
            {
                if (seg.Value == "upload")
                {
                    var r = await Core.Get(server.Id, $"/workspaces/{ws}/sqlite-files");
                    foreach (var file in r.ArrOrEmpty("files").Objs())
                    {
                        var v = "upload:" + file.Str("id");
                        var rb = new RadioButton { GroupName = group, IsChecked = Json.AsString(values[f.Key]) == v, Content = K.Row(8, K.Text(file.Str("name"), 12), K.Faint(Fmt.Bytes(file.Num("size")), 11)) };
                        rb.Checked += (_, _) => values[f.Key] = v;
                        rb.Margin = new Thickness(0, 2, 0, 2);
                        list.Children.Add(rb);
                    }
                    if (list.Children.Count == 0) list.Children.Add(K.Faint(L.T("conn.sqliteNoUploads")));
                    list.Children.Add(K.Left(K.Margin(K.Button(L.T("conn.sqliteUpload"), () => Ui.Run(async () =>
                    {
                        var dlg = new OpenFileDialog { Filter = "SQLite|*.db;*.sqlite;*.sqlite3;*.db3|*.*|*.*" };
                        if (dlg.ShowDialog() != true) return;
                        try
                        {
                            var up = await FileOps.Upload(server.Id, $"/workspaces/{ws}/sqlite-files", dlg.FileName, null, "file", bar);
                            values[f.Key] = up.Str("ref", "upload:" + up.Str("id"));
                            bar.Visibility = Visibility.Collapsed;
                            await Load();
                        }
                        catch (Exception e) { ShowError(e); }
                    }), "upload"), 0, 6, 0, 0)));
                }
                else
                {
                    var r = await Core.Get(server.Id, $"/workspaces/{ws}/sqlite-dirs");
                    var dirs = r.ArrOrEmpty("dirs").Objs().ToList();
                    if (dirs.Count == 0) list.Children.Add(K.Faint(L.T("conn.sqliteNoDirs"), 11.5, true));
                    foreach (var d in dirs)
                    {
                        list.Children.Add(K.Margin(K.Text(d.Str("path"), 11.5, TK.Text2, mono: true), 0, 6, 0, 2));
                        if (d.Str("error").Length > 0) list.Children.Add(K.Error(d.Str("error"), 11.5));
                        foreach (var file in d.ArrOrEmpty("files").Objs())
                        {
                            var path = file.Str("path");
                            var rel = path.Length > d.Str("path").Length ? path.Substring(d.Str("path").Length + 1) : path;
                            var rb = new RadioButton { GroupName = group, IsChecked = Json.AsString(values[f.Key]) == path, Content = K.Row(8, K.Text(rel, 12, TK.Text, mono: true), K.Faint(Fmt.Bytes(file.Num("size")), 11)) };
                            rb.Checked += (_, _) => values[f.Key] = path;
                            rb.Margin = new Thickness(0, 2, 0, 2);
                            list.Children.Add(rb);
                        }
                    }
                }
            }
            catch (Exception e) { list.Children.Add(K.Error(Errors.Text(e))); }
        }
        seg.Changed += _ => Ui.Run(Load);
        Ui.Run(Load);
        var box = K.Box(K.Scroll(list), TK.Input, 5, TK.Border, new Thickness(10, 6, 10, 6));
        box.MaxHeight = 220;
        return K.Col(8, K.Left(seg), box, bar);
    }

    private FrameworkElement SshPane()
    {
        var col = K.Col(0);
        var enabled = K.Check(L.T("conn.sshEnable"), Json.AsBool(ssh["enabled"]), v => { ssh["enabled"] = v; Render(); });
        col.Children.Add(K.Margin(K.Row(4, enabled, K.Info(L.T("conn.sshHelp"))), 0, 0, 0, 12));
        if (!Json.AsBool(ssh["enabled"])) return col;
        Field TextOf(string key, string ph = "")
        {
            var f = new Field(Json.AsString(ssh[key]), ph);
            f.Changed += v => ssh[key] = key == "port" ? int.TryParse(v, out var n) ? n : 22 : v;
            return f;
        }
        col.Children.Add(K.FormRow(L.T("conn.sshHost"), TextOf("host")));
        col.Children.Add(K.FormRow(L.T("conn.port"), K.Width(TextOf("port"), 100)));
        col.Children.Add(K.FormRow(L.T("auth.username"), TextOf("user")));
        col.Children.Add(K.FormRow(L.T("conn.sshAuth"), K.Left(K.Combo(new[] { ("password", L.T("auth.password")), ("key", L.T("conn.sshKey")) }, Json.AsString(ssh["auth_type"], "password"), v => { ssh["auth_type"] = v; Render(); }, 140))));
        if (Json.AsString(ssh["auth_type"]) == "key")
        {
            var key = new Field(Json.AsString(ssh["private_key"]), secretsSet.Contains("ssh.private_key") ? L.T("conn.secretKept") : "-----BEGIN OPENSSH PRIVATE KEY-----", mono: true, multiline: true);
            key.Height = 96;
            key.Changed += v => ssh["private_key"] = v;
            var load = K.Link(L.T("win.form.loadFile"), () => Ui.Run(async () =>
            {
                var dlg = new OpenFileDialog();
                if (dlg.ShowDialog() != true) return;
                key.Text = (await Core.Obj("file.read_text", Json.O("path", dlg.FileName))).Str("text");
            }));
            col.Children.Add(K.FormRow(L.T("conn.sshKey"), K.Col(4, key, K.Left(load)), null, 128, true));
            var pass = new PasswordField(secretsSet.Contains("ssh.passphrase") ? L.T("conn.secretKept") : "");
            pass.Box.PasswordChanged += (_, _) => ssh["passphrase"] = pass.Password;
            col.Children.Add(K.FormRow(L.T("conn.sshPassphrase"), pass));
        }
        else
        {
            var pw = new PasswordField(secretsSet.Contains("ssh.password") ? L.T("conn.secretKept") : "");
            pw.Box.PasswordChanged += (_, _) => ssh["password"] = pw.Password;
            col.Children.Add(K.FormRow(L.T("auth.password"), pw));
        }
        var hk = Json.AsString(ssh["host_key"]);
        col.Children.Add(K.FormRow(L.T("conn.sshHostKey"), K.Row(8, K.Grow(K.Selectable(hk.Length > 0 ? hk : L.T("conn.sshHostKeyNone"), 12, TK.Text2, mono: true)),
            hk.Length > 0 ? K.Button(L.T("common.clear"), () => { ssh["host_key"] = ""; Render(); }, kind: BtnKind.Ghost) : null), L.T("conn.sshHostKeyHelp")));
        if (hostKey != null)
        {
            var mismatch = hostKey.Bool("mismatch");
            var box = K.Box(K.Col(8,
                    K.Row(8, K.Icon(mismatch ? "warning" : "shield", 16, mismatch ? TK.Danger : TK.Accent), K.Grow(K.Text(mismatch ? L.T("conn.hostKeyMismatch") : L.T("conn.hostKeyFirst"), 12.5, mismatch ? TK.Danger : TK.Text, wrap: true))),
                    K.Selectable(hostKey.Str("key_type") + " " + hostKey.Str("fingerprint"), 12, TK.Text, mono: true),
                    K.Left(K.Button(L.T("conn.trustHostKey"), () => { ssh["host_key"] = hostKey.Str("fingerprint"); hostKey = null; Render(); Ui.Run(Test); }, "shield", mismatch ? BtnKind.Danger : BtnKind.Primary))),
                mismatch ? TK.DangerSoft : TK.AccentSoft, 6, null, new Thickness(12));
            col.Children.Add(box);
        }
        return col;
    }

    private FrameworkElement ProxyPane()
    {
        var col = K.Col(0);
        col.Children.Add(K.FormRow(L.T("conn.proxyType"), K.Left(K.Combo(new[] { ("", L.T("conn.proxyNone")), ("socks5", "SOCKS5"), ("http", "HTTP CONNECT") }, Json.AsString(proxy["type"]), v => { proxy["type"] = v; Render(); }, 180)), L.T("conn.proxyHelp")));
        if (Json.AsString(proxy["type"]).Length == 0) return col;
        Field TextOf(string key)
        {
            var f = new Field(Json.AsString(proxy[key]));
            f.Changed += v => proxy[key] = key == "port" ? int.TryParse(v, out var n) ? n : 0 : v;
            return f;
        }
        col.Children.Add(K.FormRow(L.T("conn.proxyHost"), TextOf("host")));
        col.Children.Add(K.FormRow(L.T("conn.port"), K.Width(TextOf("port"), 100)));
        col.Children.Add(K.FormRow(L.T("auth.username") + " (" + L.T("common.optional") + ")", TextOf("username")));
        var pw = new PasswordField(secretsSet.Contains("proxy.password") ? L.T("conn.secretKept") : "");
        pw.Box.PasswordChanged += (_, _) => proxy["password"] = pw.Password;
        col.Children.Add(K.FormRow(L.T("auth.password"), pw));
        return col;
    }

    private FrameworkElement AiPane()
    {
        var col = K.Col(8, K.Text(L.T("conn.aiIntro"), 12, TK.Text2, wrap: true));
        var levels = new[]
        {
            ("hidden", "conn.ai.hidden", "conn.ai.hiddenDesc", false), ("read", "conn.ai.read", "conn.ai.readDesc", false),
            ("write_confirm", "conn.ai.writeConfirm", "conn.ai.writeConfirmDesc", false), ("write_auto", "conn.ai.writeAuto", "conn.ai.writeAutoDesc", false),
            ("full", "conn.ai.full", "conn.ai.fullDesc", !server.System.Bool("allow_ai_full_access")),
        };
        var group = "ai" + Guid.NewGuid().ToString("N");
        foreach (var (v, label, desc, disabled) in levels)
        {
            var rb = new RadioButton { GroupName = group, IsChecked = aiLevel == v, IsEnabled = !disabled, Content = K.Col(2, K.Text(L.T(label), 12.5, TK.Text, FontWeights.SemiBold), K.Text(L.T(desc), 12, TK.Text2, wrap: true)) };
            rb.Checked += (_, _) => aiLevel = v;
            var box = K.Box(rb, aiLevel == v ? TK.AccentSoft : null, 6, aiLevel == v ? TK.Accent : TK.Border, new Thickness(12, 8, 12, 8));
            rb.Checked += (_, _) => Render();
            col.Children.Add(box);
        }
        var allow = new Field(aiAllow, "shop.orders\nshop.order_*\nanalytics.*", mono: true, multiline: true);
        allow.Height = 76;
        allow.Changed += v => aiAllow = v;
        col.Children.Add(K.Row(4, K.Text(L.T("conn.aiAllow"), 12, TK.Text2), K.Info(L.T("conn.aiAllowHelp"))));
        col.Children.Add(allow);
        return col;
    }

    private FrameworkElement AdvancedPane()
    {
        var form = new FormView(drv!.Form, values, secretsSet, "advanced", conn == null);
        var ro = K.Check(L.T("conn.readOnly"), readOnly, v => readOnly = v);
        var notesBox = new Field(notes, "", multiline: true);
        notesBox.Height = 70;
        notesBox.Changed += v => notes = v;
        return K.Col(0, form, K.Margin(K.Row(4, ro, K.Info(L.T("conn.readOnlyHelp"))), 128, 0, 0, 12), K.FormRow(L.T("conn.notes"), notesBox, null, 128, true));
    }

    private JObj Payload()
    {
        var form = new FormView(drv!.Form, values, secretsSet, null, false);
        var prm = form.Collect();
        if (Json.AsString(values["file_mode"]) == "local_path")
        {
            // 本机文件就地打开（desktop.md §5.3）：参数换成 file_mode + path，不带上传引用
            if (drv.Form.FirstOrDefault(x => x.Type == "sqlite_file") is { } ff) prm.Remove(ff.Key);
            prm["file_mode"] = "local_path";
            prm["path"] = Json.AsString(values["path"]);
        }
        var p = Json.O("name", name.Trim(), "driver", drv.Id, "params", prm, "color", color, "folder", folder.Trim(), "env", env, "read_only", readOnly,
            "ai_level", aiLevel, "ai_allow", Json.A(aiAllow.Split('\n', ',').Select(x => x.Trim()).Where(x => x.Length > 0)), "notes", notes);
        if (drv.Network)
        {
            var s = ssh.Clone();
            foreach (var k in new[] { "password", "private_key", "passphrase" })
                if (s.Str(k).Length == 0) s.Remove(k);
            var px = proxy.Clone();
            if (px.Str("password").Length == 0) px.Remove("password");
            p["network"] = Json.O("ssh", s, "proxy", px);
        }
        return p;
    }

    private async Task Test()
    {
        if (drv == null) return;
        ClearError();
        okText.Text = "";
        hostKey = null;
        test.IsEnabled = false;
        try
        {
            var body = Payload();
            body["id"] = conn?.Id ?? "";
            var r = await Core.Post(server.Id, $"/workspaces/{ws}/connections/test", body);
            var srv = r.ObjOrEmpty("server");
            okText.Text = L.T("explorer.testOk", "product", srv.Str("product"), "version", srv.Str("version"), "ms", r.Num("latency_ms"));
        }
        catch (CoreError e) when (e.Code is "ssh_host_key_unknown" or "ssh_host_key_mismatch")
        {
            hostKey = Json.O("fingerprint", e.Extra?.Str("fingerprint") ?? "", "key_type", e.Extra?.Str("key_type") ?? "", "mismatch", e.Code == "ssh_host_key_mismatch");
            tab = "ssh";
            Render();
        }
        catch (Exception e) { ShowError(e); }
        finally { test.IsEnabled = true; }
    }

    private async Task Save()
    {
        if (drv == null) return;
        ClearError();
        if (name.Trim().Length == 0)
        {
            ShowError(L.T("common.required") + "：" + L.T("common.name"));
            return;
        }
        save.IsEnabled = false;
        try
        {
            var body = Payload();
            if (conn != null) await Core.Put(server.Id, $"/connections/{conn.Id}", body);
            else await Core.Post(server.Id, $"/workspaces/{ws}/connections", body);
            AppState.InvalidateConns(server.Id, ws);
            await AppState.Connections(server.Id, ws, true);
            Accept();
        }
        catch (Exception e) { ShowError(e); }
        finally { save.IsEnabled = true; }
    }

    /// <summary>拖到文件夹：用连接现有配置原样提交，只改 folder（密钥不传即保持原值，spec §5.3）</summary>
    public static async Task MoveToFolder(ConnInfo c, string folder)
    {
        var body = Json.O("name", c.Name, "driver", c.Driver, "params", c.Params, "network", c.Network, "color", c.Color, "folder", folder, "env", c.Env,
            "read_only", c.ReadOnly, "ai_level", c.AiLevel, "ai_allow", Json.A(c.AiAllow), "notes", c.Notes);
        try
        {
            await Core.Put(c.Server.Id, $"/connections/{c.Id}", body);
            AppState.InvalidateConns(c.Server.Id, c.WorkspaceId);
            await AppState.Connections(c.Server.Id, c.WorkspaceId, true);
        }
        catch (Exception e) { Toast.Error(e); }
    }
}
