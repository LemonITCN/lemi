using System.Windows;
using System.Windows.Controls;
using System.Windows.Threading;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 新建 / 编辑存储目标（网页版 TargetEditor.vue）：选类型（本地目录只对实例管理员开放）→ 按类型的字段描述通用渲染配置（kinds 接口给字段）
/// → 测试连接（SFTP 首次连接确认主机指纹）→ 保存；百度网盘保存后留在对话框里扫码授权。密钥字段只写不读：已设置时留空即保持原值，
/// 可选的密钥可以显式清除（请求里的 clear）。
/// </summary>
internal sealed class BackupTargetEditor : Dialog
{
    private readonly BackupData data;
    private readonly JObj? original;
    private readonly Action<JObj>? onSaved;
    private JObj? saved;
    private string kind = "", autoName = "";
    private JObj config = new();
    private readonly List<string> clear = new();
    private HashSet<string> secretsSet = new();
    private JObj? hostKey;
    private string testText = "";
    private bool testOk, testing, saving;
    private readonly Field nameBox = new("", "");
    private readonly Region view;
    private Btn? saveBtn;
    private FormView? form;
    private BackupBaiduAuth? baidu;

    public static void Open(BackupData data, JObj? target, DependencyObject? anchor, Action<JObj>? onSaved = null)
    {
        var d = new BackupTargetEditor(data, target, onSaved);
        BackupUi.OwnTo(d, anchor);
        try { d.ShowModal(); }
        finally { d.baidu?.Stop(); }
    }

    private BackupTargetEditor(BackupData data, JObj? target, Action<JObj>? onSaved)
        : base(target == null ? L.T("backup.targets.new") : L.T("backup.targets.edit"), 680, 620, resizable: true)
    {
        this.data = data;
        original = target;
        this.onSaved = onSaved;
        saved = target;
        nameBox.Changed += _ =>
        {
            if (saveBtn != null) saveBtn.IsEnabled = nameBox.Text.Trim().Length > 0;
        };
        if (target != null)
        {
            kind = target.Str("kind");
            nameBox.Text = target.Str("name");
            config = target.ObjOrEmpty("config").Clone();
            secretsSet = new HashSet<string>(target.Strs("secrets_set"));
            MakeForm();
        }
        view = new Region(BuildView);
        SetBody(view, scroll: true);
        Render();
        // 类型清单通常已经取过；没有时（直接从设置页打开）补取一次
        if (data.Kinds.Count == 0)
            Loaded += (_, _) => Ui.Run(async () =>
            {
                await data.Load(withRuns: false);
                if (kind.Length > 0) MakeForm();
                Render();
            });
    }

    private JObj? KindInfo => data.Kind(kind);

    private void MakeForm()
    {
        var fields = KindInfo?.ArrOrEmpty("fields").Objs().Select(FormField.From).ToList() ?? new List<FormField>();
        // FormView 在构造时就排一遍；标签宽度与自定义字段要在设好之后重排一次才生效
        form = new FormView(fields, config, secretsSet, null, applyDefaults: saved == null) { LabelWidth = 120, Custom = SecretField };
        form.Build();
    }

    private void Render()
    {
        view.Refresh();
        UpdateFooter();
    }

    private void UpdateFooter()
    {
        Footer.Children.Clear();
        saveBtn = null;
        if (kind.Length == 0)
        {
            AddButton(L.T("common.cancel"), Cancel);
            return;
        }
        // 返回重选类型：上一种类型的配置与测试结果不能带到新类型上
        if (original == null && saved == null) AddButton(L.T("common.back"), Back, BtnKind.Ghost);
        if (testing) Footer.Children.Add(BackupUi.BusyButton(L.T("backup.targets.testing")));
        else AddButton(L.T("backup.targets.test"), () => Ui.Run(Test), BtnKind.Secondary, "plug");
        AddButton(saved != null && original == null ? L.T("common.close") : L.T("common.cancel"), Cancel);
        if (saving) Footer.Children.Add(BackupUi.BusyButton(L.T("common.save")));
        else
        {
            saveBtn = AddButton(L.T("common.save"), () => Ui.Run(Save), BtnKind.Primary);
            saveBtn.IsEnabled = nameBox.Text.Trim().Length > 0;
        }
    }

    private UIElement BuildView()
    {
        if (kind.Length == 0) return KindPicker();
        var col = K.Col(0);
        var badge = K.Box(K.Row(5, K.Icon(BackupUi.KindIcon(kind), 13, TK.Text2), K.Text(data.KindName(kind), 12, TK.Text, FontWeights.SemiBold)), TK.Hover, 4, null, new Thickness(8, 3, 8, 3));
        col.Children.Add(K.Margin(K.Left(badge), 0, 0, 0, 12));
        col.Children.Add(K.FormRow(L.T("common.name"), nameBox, null, 120));
        // 表单与授权面板是常驻控件（保留输入与轮询状态），挂到新内容前先从上一次的内容上摘下来
        if (form != null)
        {
            Region.Detach(form);
            col.Children.Add(form);
        }
        if (hostKey != null) col.Children.Add(K.Margin(HostKeyBox(hostKey), 0, 6, 0, 0));
        if (testText.Length > 0) col.Children.Add(K.Margin(BackupUi.Note(testOk ? "success" : "danger", testText), 0, 6, 0, 0));
        if (kind == "baidu")
        {
            if (saved != null)
            {
                baidu ??= new BackupBaiduAuth(data, saved.Str("id"), saved.Strs("secrets_set").Contains("access_token"), () =>
                {
                    Toast.Success(L.T("backup.targets.baiduDone"));
                    if (saved != null) onSaved?.Invoke(saved);
                });
                Region.Detach(baidu);
                col.Children.Add(K.Margin(baidu, 0, 10, 0, 0));
            }
            else col.Children.Add(K.Margin(K.Row(6, K.Icon("info", 13, TK.Text3), K.Text(L.T("backup.targets.saveFirst"), 12, TK.Text2)), 0, 10, 0, 0));
        }
        return col;
    }

    /// <summary>选类型：图标 + 名称的方块（本地目录只给实例管理员）</summary>
    private FrameworkElement KindPicker()
    {
        var choices = data.Kinds.Where(k => !k.Bool("admin_only") || data.InstanceAdmin).ToList();
        var grid = new UniformGrid2(4);
        foreach (var k in choices)
        {
            var id = k.Str("id");
            var b = new Btn
            {
                Height = 78, Margin = new Thickness(0, 0, 10, 10), CornerRadius = new CornerRadius(8), BorderThickness = new Thickness(1), NormalKey = TK.Bg, BorderKey = TK.BorderStrong,
                HoverKey = TK.AccentSoft, HoverBorderKey = TK.Accent,
                Child = K.Center(K.Col(8, K.Center(K.Icon(BackupUi.KindIcon(id), 22, TK.Text2)), K.Center(K.Text(BackupUi.KindName(k), 12, TK.Text)))),
            };
            b.UpdateLook();
            b.Click += () => ChooseKind(id);
            grid.Children.Add(b);
        }
        if (data.Kinds.Count == 0) grid.Children.Add(K.Spin(18));
        var head = K.Row(4, K.Text(L.T("backup.targets.chooseKind"), 12.5, TK.Text2), data.InstanceAdmin ? null : K.Info(L.T("backup.targets.adminOnly")));
        return K.Col(12, head, grid);
    }

    /// <summary>名称默认取类型名；换类型时没改过的默认名跟着换，自己填的保留</summary>
    private void ChooseKind(string id)
    {
        kind = id;
        var def = data.KindName(id);
        if (nameBox.Text.Trim().Length == 0 || nameBox.Text == autoName) nameBox.Text = def;
        autoName = def;
        config = new JObj();
        clear.Clear();
        MakeForm();
        Render();
    }

    private void Back()
    {
        kind = "";
        config = new JObj();
        clear.Clear();
        form = null;
        hostKey = null;
        testText = "";
        Render();
    }

    /// <summary>已设置的可选密钥：输入框旁边加「清除」（网页版 FieldsForm 的 clearSecret）</summary>
    private FrameworkElement? SecretField(FormField f)
    {
        if (!f.Secret || f.Required || !secretsSet.Contains(f.Key)) return null;
        var cleared = clear.Contains(f.Key);
        var hint = cleared ? f.Placeholder : L.T("backup.targets.secretKept");
        FrameworkElement input;
        if (f.Type == "textarea")
        {
            var t = new Field(Json.AsString(config[f.Key]), hint, mono: true, multiline: true) { Height = 84 };
            t.Changed += v => SetSecret(f.Key, v);
            input = t;
        }
        else
        {
            var p = new PasswordField(hint) { Password = Json.AsString(config[f.Key]) };
            p.Box.PasswordChanged += (_, _) => SetSecret(f.Key, p.Password);
            input = p;
        }
        var link = cleared ? null : K.Link(L.T("backup.targets.clearSecret"), () =>
        {
            config.Remove(f.Key);
            if (!clear.Contains(f.Key)) clear.Add(f.Key);
            form?.Build();
        });
        return K.Row(8, K.Grow(input), link);
    }

    private void SetSecret(string key, string v)
    {
        config[key] = v;
        if (v.Length > 0) clear.Remove(key);
    }

    private JObj RequestBody() => Json.O("name", nameBox.Text.Trim(), "kind", kind, "config", form?.Collect() ?? config.Clone(), "clear", Json.A(clear));

    /// <summary>SFTP 主机指纹确认：首次连接核对后确认；指纹变了用危险色（可能遭到中间人攻击）</summary>
    private FrameworkElement HostKeyBox(JObj hk)
    {
        var mismatch = hk.Bool("mismatch");
        var fp = hk.Str("fingerprint");
        var col = K.Col(8,
            K.Row(6, K.Icon(mismatch ? "warning" : "shield", 15, mismatch ? TK.Danger : TK.Accent), K.Text(L.T("backup.targets.hostKeyTitle"), 12.5, TK.Text, FontWeights.SemiBold)),
            K.Text(mismatch ? L.T("backup.targets.hostKeyMismatch") : L.T("backup.targets.hostKeyUnknown"), 12, mismatch ? TK.Danger : TK.Text2, wrap: true),
            K.Box(K.Row(8, K.Grow(K.Selectable(fp, 12.5, TK.Text, mono: true)), hk.Str("key_type").Length > 0 ? K.Faint(hk.Str("key_type"), 11.5) : null), TK.Bg, 4, TK.Border, new Thickness(8, 5, 8, 5)),
            K.Left(K.Button(L.T("backup.targets.hostKeyAccept"), () =>
            {
                config["host_key_sha256"] = fp;
                hostKey = null;
                form?.Build();
                Render();
                Ui.Run(Test);
            }, "shield", mismatch ? BtnKind.Danger : BtnKind.Primary)));
        return K.Box(col, mismatch ? TK.DangerSoft : TK.AccentSoft, 6, mismatch ? TK.Danger : TK.Accent, new Thickness(12, 10, 12, 10));
    }

    private static JObj? HostKeyOf(Exception e)
    {
        if (e is not CoreError ce || !ce.Code.StartsWith("sftp_host_key", StringComparison.Ordinal)) return null;
        return Json.O("fingerprint", ce.Extra?.Str("fingerprint") ?? "", "key_type", ce.Extra?.Str("key_type") ?? "", "mismatch", ce.Code == "sftp_host_key_mismatch");
    }

    /// <summary>用当前表单测试（带 id 时服务端沿用已保存的密钥）</summary>
    private async Task Test()
    {
        if (testing || kind.Length == 0) return;
        testing = true;
        testText = "";
        hostKey = null;
        ClearError();
        Render();
        try
        {
            var body = RequestBody();
            if (saved != null) body["id"] = saved.Str("id");
            var r = await Core.Post(data.Server, data.P("/targets/test"), body);
            testOk = true;
            testText = L.T("backup.targets.testOk", "ms", r.Num("latency_ms"));
        }
        catch (Exception e)
        {
            hostKey = HostKeyOf(e);
            if (hostKey == null)
            {
                testOk = false;
                testText = Errors.Text(e);
            }
        }
        finally
        {
            testing = false;
            Render();
        }
    }

    private async Task Save()
    {
        if (saving || nameBox.Text.Trim().Length == 0) return;
        saving = true;
        ClearError();
        UpdateFooter();
        try
        {
            var r = saved != null
                ? await Core.Put(data.Server, data.P("/targets/" + saved.Str("id")), RequestBody())
                : await Core.Post(data.Server, data.P("/targets"), RequestBody());
            Toast.Success(L.T("common.saved"));
            onSaved?.Invoke(r);
            if (kind == "baidu" && saved == null)
            {
                // 留在对话框里扫码授权：之后按「编辑」处理（密钥已保存）
                saved = r;
                secretsSet = new HashSet<string>(r.Strs("secrets_set"));
                MakeForm();
                saving = false;
                Render();
                return;
            }
            Accept();
        }
        catch (Exception e)
        {
            hostKey = HostKeyOf(e);
            if (hostKey == null) ShowError(e);
            Render();
        }
        finally
        {
            saving = false;
            UpdateFooter();
        }
    }
}

/// <summary>
/// 百度网盘设备码授权（网页版 BaiduAuth.vue）：取设备码 → 显示二维码（授权页地址，由核心 qr.encode 编码）与用户码 → 按间隔轮询（太快时加 5 秒），
/// 授权后令牌由服务端加密写回目标配置；过期后可以重新获取。
/// </summary>
internal sealed class BackupBaiduAuth : Border
{
    private readonly BackupData data;
    private readonly string targetId;
    private readonly Action onDone;
    private string state;
    private JObj? dev;
    /// <summary>授权页地址的二维码（核心 qr.encode 的 {size, bits}，格式同两步验证的二维码）；编码失败时为 null，只显示链接与用户码</summary>
    private JObj? qr;
    private string error = "";
    private bool busy;
    private int interval = 5;
    private DateTime deadline;
    private DispatcherTimer? timer;
    private readonly Region view;

    public BackupBaiduAuth(BackupData data, string targetId, bool authorized, Action onDone)
    {
        this.data = data;
        this.targetId = targetId;
        this.onDone = onDone;
        state = authorized ? "done" : "idle";
        view = new Region(Build);
        Child = view;
        Padding = new Thickness(12, 10, 12, 12);
        CornerRadius = new CornerRadius(6);
        BorderThickness = new Thickness(1);
        SetResourceReference(BorderBrushProperty, TK.Border);
    }

    /// <summary>对话框关闭时停止轮询</summary>
    public void Stop()
    {
        timer?.Stop();
        timer = null;
        if (state == "waiting") state = "idle";
    }

    private UIElement Build()
    {
        var col = K.Col(10, K.Row(6, K.Icon("cloud", 15, TK.Text2), K.Text(L.T("backup.targets.baidu"), 12.5, TK.Text, FontWeights.SemiBold),
            state == "done" ? K.Badge(L.T("backup.targets.baiduAuthorized"), TK.Success, TK.Hover, 11) : null));
        if (state == "waiting" && dev != null)
        {
            var url = dev.Str("verification_url");
            var userCode = dev.Str("user_code");
            // 二维码必须黑白分明：深色主题下也放在白底上
            var qrBox = qr == null ? null : new Border { Background = System.Windows.Media.Brushes.White, Padding = new Thickness(4), CornerRadius = new CornerRadius(4), Child = ServerDialogs.QrImage(qr, 168), VerticalAlignment = VerticalAlignment.Top };
            var link = new Btn { NormalKey = null, HoverKey = null, PressedKey = null, Child = K.Text(url, 12, TK.Accent, mono: true, wrap: true), HorizontalAlignment = HorizontalAlignment.Left };
            link.Click += () => MainWindow.OpenUrl(url);
            var info = K.Col(8,
                K.Text(L.T("backup.targets.baiduScan"), 12, TK.Text2, wrap: true),
                link,
                K.Row(8, K.Text(L.T("backup.targets.baiduCode"), 12, TK.Text3), K.Selectable(userCode, 18, TK.Text, mono: true, wrap: false),
                    K.IconButton("copy", L.T("common.copy"), () => { if (Clipboard2.SetText(userCode)) Toast.Success(L.T("common.copied")); }, 13, 22)),
                K.Row(6, K.Spin(11), K.Text(L.T("backup.targets.baiduWaiting"), 12, TK.Text3)));
            col.Children.Add(K.Row(16, qrBox, K.Grow(K.Top(info))));
        }
        else if (state == "expired") col.Children.Add(K.Text(L.T("backup.targets.baiduExpired"), 12, TK.Warning));
        if (error.Length > 0) col.Children.Add(K.Text(error, 12, TK.Danger, wrap: true));
        if (state != "waiting")
            col.Children.Add(K.Left(busy ? BackupUi.BusyButton(L.T("backup.targets.baiduAuthorize"))
                : K.Button(state == "done" ? L.T("backup.targets.baiduReauthorize") : L.T("backup.targets.baiduAuthorize"), () => Ui.Run(Begin), "key")));
        return col;
    }

    private async Task Begin()
    {
        busy = true;
        error = "";
        view.Refresh();
        try
        {
            dev = await Core.Post(data.Server, data.P($"/targets/{targetId}/baidu/device"));
            qr = await QrOf(dev.Str("verification_url"));
            interval = Math.Max(5, dev.Int("interval", 5));
            deadline = DateTime.UtcNow.AddSeconds(dev.Int("expires_in", 300) > 0 ? dev.Int("expires_in", 300) : 300);
            state = "waiting";
            Schedule();
        }
        catch (Exception e) { error = Errors.Text(e); }
        finally
        {
            busy = false;
            view.Refresh();
        }
    }

    /// <summary>
    /// 授权页地址交给核心编码成二维码（qr.encode，docs/desktop.md §4.3）。编不出来（地址为空或太长、核心版本旧）时不影响授权：
    /// 记日志，只显示链接与用户码
    /// </summary>
    private static async Task<JObj?> QrOf(string text)
    {
        if (text.Length == 0) return null;
        try
        {
            var q = await Core.Obj("qr.encode", Json.O("text", text));
            return q.Int("size") > 0 && q.Str("bits").Length > 0 ? q : null;
        }
        catch (Exception e)
        {
            Log.Error("授权页地址编码成二维码失败：" + e.Message);
            return null;
        }
    }

    private void Schedule()
    {
        timer?.Stop();
        timer = Ui.After(interval * 1000, () => Ui.Run(Poll));
    }

    private async Task Poll()
    {
        if (state != "waiting" || dev == null) return;
        if (DateTime.UtcNow > deadline)
        {
            state = "expired";
            view.Refresh();
            return;
        }
        try
        {
            var r = await Core.Post(data.Server, data.P($"/targets/{targetId}/baidu/poll"), Json.O("device_code", dev.Str("device_code")));
            if (state != "waiting") return;
            if (r.Bool("authorized"))
            {
                state = "done";
                view.Refresh();
                onDone();
                return;
            }
            if (r.Bool("slow_down")) interval += 5;
            Schedule();
        }
        catch (Exception e)
        {
            error = Errors.Text(e);
            state = "idle";
            view.Refresh();
        }
    }
}
