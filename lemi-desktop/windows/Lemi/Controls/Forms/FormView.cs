using System.Globalization;
using System.Windows;
using System.Windows.Controls;
using Microsoft.Win32;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 通用表单渲染（驱动 Info.form、存储目标与通知渠道的 kinds 共用）：text / password / number / select / bool / textarea / file，
/// show_if 条件显示、按 group 分组、help 进「i」说明气泡；密钥字段只写不读（已设置时留空表示保持原值）。
/// </summary>
internal sealed class FormView : Border
{
    private readonly List<FormField> fields;
    private readonly HashSet<string> secretsSet;
    private readonly string? group;
    public readonly JObj Values;
    private readonly Flex col = new() { Horizontal = false, Spacing = 0 };
    private double labelWidth = 132;
    private Func<FormField, FrameworkElement?>? custom;

    /// <summary>标签列宽度（设置后重新排版：构造函数里已经排过一次，对象初始化器里的设置要在这里生效）</summary>
    public double LabelWidth
    {
        get => labelWidth;
        set
        {
            labelWidth = value;
            Build();
        }
    }

    /// <summary>页面自己渲染的字段（例如 SQLite 文件选择）：返回 null 表示按通用方式渲染；设置后重新排版</summary>
    public Func<FormField, FrameworkElement?>? Custom
    {
        get => custom;
        set
        {
            custom = value;
            Build();
        }
    }
    public event Action<string>? Changed;

    public FormView(IEnumerable<FormField> fields, JObj values, IEnumerable<string>? secretsSet = null, string? group = null, bool applyDefaults = true)
    {
        this.fields = fields.ToList();
        this.secretsSet = new HashSet<string>(secretsSet ?? Array.Empty<string>());
        this.group = group;
        Values = values;
        if (applyDefaults)
            foreach (var f in this.fields)
                if (!Values.Has(f.Key) && f.Default != null) Values[f.Key] = Json.Clone(f.Default);
        Child = col;
        Build();
    }

    public bool HasFields => fields.Any(InGroup);

    private bool InGroup(FormField f) => group == null || (f.Group.Length == 0 ? "basic" : f.Group) == group;

    public bool Visible(FormField f)
    {
        foreach (var kv in f.ShowIf)
        {
            var cur = Json.AsString(Values[kv.Key]);
            if (!kv.Value.Contains(cur)) return false;
        }
        return true;
    }

    public void Build()
    {
        col.Children.Clear();
        foreach (var f in fields)
        {
            if (!InGroup(f) || !Visible(f)) continue;
            var own = Custom?.Invoke(f);
            if (own != null)
            {
                col.Children.Add(K.FormRow(f.DisplayLabel, own, f.DisplayHelp.Length > 0 ? f.DisplayHelp : null, LabelWidth, top: true));
                continue;
            }
            if (f.Type == "bool")
            {
                var cb = K.Check(f.DisplayLabel, Json.AsBool(Values[f.Key]), v => Set(f, v));
                var row = K.Row(4, cb, f.DisplayHelp.Length > 0 ? K.Info(f.DisplayHelp) : null);
                row.Margin = new Thickness(LabelWidth, 0, 0, 10);
                col.Children.Add(row);
                continue;
            }
            var label = f.DisplayLabel + (f.Required ? " *" : "");
            col.Children.Add(K.FormRow(label, Control(f), f.DisplayHelp.Length > 0 ? f.DisplayHelp : null, LabelWidth, top: f.Type == "textarea"));
        }
    }

    private FrameworkElement Control(FormField f)
    {
        var cur = Values[f.Key];
        switch (f.Type)
        {
            case "select":
            {
                var cb = K.Combo(f.Options, Json.AsString(cur), v => Set(f, v), 160);
                return cb;
            }
            case "password":
            {
                var p = new PasswordField(f.Secret && secretsSet.Contains(f.Key) ? L.T("conn.secretKept") : f.Placeholder);
                p.Password = Json.AsString(cur);
                p.Box.PasswordChanged += (_, _) => Set(f, p.Password, rebuild: false);
                return p;
            }
            case "textarea":
            {
                var t = new Field(Json.AsString(cur), f.Secret && secretsSet.Contains(f.Key) ? L.T("conn.secretKept") : f.Placeholder.Length > 0 ? f.Placeholder : "", mono: true, multiline: true);
                t.Height = 84;
                t.Changed += v => Set(f, v, rebuild: false);
                var load = K.Link(L.T("win.form.loadFile"), () => Ui.Run(async () =>
                {
                    var dlg = new OpenFileDialog { Filter = L.T("win.form.certFiles") + "|*.pem;*.crt;*.cer;*.key;*.txt|*.*|*.*" };
                    if (dlg.ShowDialog() != true) return;
                    try
                    {
                        var r = await Core.Obj("file.read_text", Json.O("path", dlg.FileName));
                        t.Text = r.Str("text");
                    }
                    catch (Exception e) { Toast.Error(e); }
                }));
                return K.Col(4, t, K.Left(load));
            }
            case "file":
            {
                var t = new Field(Json.AsString(cur), f.Placeholder);
                t.Changed += v => Set(f, v, rebuild: false);
                var browse = K.Button(L.T("win.form.browse"), () =>
                {
                    var dlg = new OpenFileDialog();
                    if (dlg.ShowDialog() == true) t.Text = dlg.FileName;
                });
                return K.Row(6, K.Grow(t), browse);
            }
            case "number":
            {
                var t = new Field(cur is double d ? Json.FormatNumber(d) : Json.AsString(cur), f.Placeholder);
                t.Width = 140;
                t.HorizontalAlignment = HorizontalAlignment.Left;
                t.Changed += v =>
                {
                    if (v.Trim().Length == 0) Set(f, null, rebuild: false);
                    else if (double.TryParse(v, NumberStyles.Float, CultureInfo.InvariantCulture, out var n)) Set(f, n, rebuild: false);
                    else Set(f, v, rebuild: false);
                };
                return t;
            }
            default:
            {
                var t = new Field(Json.AsString(cur), f.Secret && secretsSet.Contains(f.Key) ? L.T("conn.secretKept") : f.Placeholder);
                t.Changed += v => Set(f, v, rebuild: false);
                return t;
            }
        }
    }

    private void Set(FormField f, object? v, bool rebuild = true)
    {
        Values[f.Key] = v;
        Changed?.Invoke(f.Key);
        // 别的字段依赖这个字段的取值（show_if）时重新排
        if (rebuild && fields.Any(x => x.ShowIf.ContainsKey(f.Key))) Ui.Post(Build);
    }

    /// <summary>提交用的值：只含表单里的字段；密钥字段留空时不传（保持原值）；数字转成数</summary>
    public JObj Collect()
    {
        var o = new JObj();
        foreach (var f in fields)
        {
            if (!Values.Has(f.Key)) continue;
            var v = Values[f.Key];
            if (f.Secret && (v == null || v is string s && s.Length == 0)) continue;
            if (f.Type == "number" && v is string ns && double.TryParse(ns, NumberStyles.Float, CultureInfo.InvariantCulture, out var n)) v = n;
            o[f.Key] = v;
        }
        return o;
    }

    /// <summary>第一个没填的必填字段（只看当前可见的）</summary>
    public FormField? Missing()
    {
        foreach (var f in fields)
        {
            if (!f.Required || !Visible(f) || f.Type == "bool") continue;
            var v = Values[f.Key];
            var empty = v == null || v is string s && s.Trim().Length == 0;
            if (empty && !(f.Secret && secretsSet.Contains(f.Key))) return f;
        }
        return null;
    }
}
