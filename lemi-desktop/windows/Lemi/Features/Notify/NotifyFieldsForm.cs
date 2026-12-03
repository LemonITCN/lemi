using System.Globalization;
using System.Text.RegularExpressions;
using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 按服务端给的字段描述渲染渠道配置（网页版 notify/FieldsForm.vue）：text / password / number / select / bool / textarea / list，
/// show_if 条件显示（没填的字段按默认值判断）、help 进「i」说明气泡。密钥字段只写不读：已设置时占位提示「留空则保持不变」，
/// 可选的密钥可以显式清除（加入 clear 列表）。list 每行一个或用逗号、分号分隔，提交为数组。
/// </summary>
internal sealed class NotifyFieldsForm : Border
{
    private readonly List<FormField> fields;
    private readonly HashSet<string> secretsSet;
    public readonly JObj Config;
    public readonly List<string> Clear;
    private readonly Flex col = new() { Horizontal = false, Spacing = 0 };
    public double LabelWidth = 120;
    public event Action? Changed;

    private static readonly Regex ListSplit = new(@"[\n,，;；]+", RegexOptions.Compiled);

    public NotifyFieldsForm(JArr fieldDefs, JObj config, List<string> clear, IEnumerable<string>? secretsSet)
    {
        fields = fieldDefs.Objs().Select(FormField.From).ToList();
        this.secretsSet = new HashSet<string>(secretsSet ?? Array.Empty<string>());
        Config = config;
        Clear = clear;
        Child = col;
        Build();
    }

    private object? DefaultOf(string key) => fields.FirstOrDefault(f => f.Key == key)?.Default;

    /// <summary>show_if：每个依赖字段的当前值（没填时用它的默认值）都在允许的取值里</summary>
    private bool Visible(FormField f) => f.ShowIf.All(kv =>
    {
        var v = Config.Has(kv.Key) ? Config[kv.Key] : DefaultOf(kv.Key);
        return kv.Value.Contains(v == null ? "" : Json.AsString(v));
    });

    private bool IsSet(FormField f) => f.Secret && secretsSet.Contains(f.Key) && !Clear.Contains(f.Key);

    private string Placeholder(FormField f) => IsSet(f) ? L.T("notify.secretKept") : f.Placeholder;

    public void Build()
    {
        col.Children.Clear();
        foreach (var f in fields)
        {
            if (!Visible(f)) continue;
            var help = f.DisplayHelp.Length > 0 ? f.DisplayHelp : null;
            if (f.Type == "bool")
            {
                var sw = new ToggleSwitch(BoolValue(f));
                sw.Changed += v => Set(f, v, true);
                AutomationProperties2.SetName(sw, f.DisplayLabel);
                col.Children.Add(K.FormRow("", K.Row(8, sw, K.Text(f.DisplayLabel, 12.5, TK.Text), help == null ? null : K.Info(help)), null, LabelWidth));
                continue;
            }
            FrameworkElement control = Control(f);
            if (IsSet(f) && !f.Required) control = K.Row(8, K.Grow(control), K.Link(L.T("notify.clearSecret"), () => ClearSecret(f)));
            col.Children.Add(K.FormRow(f.DisplayLabel + (f.Required ? " *" : ""), control, help, LabelWidth, top: f.Type is "textarea" or "list"));
        }
    }

    private bool BoolValue(FormField f)
    {
        if (!Config.Has(f.Key)) return Json.AsBool(f.Default);
        var v = Config[f.Key];
        return v is true || v is string s && s == "true";
    }

    private FrameworkElement Control(FormField f)
    {
        var cur = Config[f.Key];
        switch (f.Type)
        {
            case "select":
            {
                var v = Config.Has(f.Key) ? Json.AsString(cur) : Json.AsString(f.Default);
                return K.Left(K.Combo(f.Options, v, x => Set(f, x, true), 220));
            }
            case "textarea":
            {
                var t = new Field(Json.AsString(cur), Placeholder(f), mono: f.Secret || f.Key is "private_key" or "body", multiline: true) { Height = 84 };
                t.Changed += x => Set(f, x, false);
                return t;
            }
            case "list":
            {
                var text = cur is JArr a ? string.Join("\n", a.Strs()) : Json.AsString(cur);
                var t = new Field(text, f.Placeholder, multiline: true) { Height = 66 };
                t.Changed += x => Set(f, Json.A(ListSplit.Split(x).Select(s => s.Trim()).Where(s => s.Length > 0)), false);
                return t;
            }
            case "password":
            {
                var p = new PasswordField(Placeholder(f)) { Password = Json.AsString(cur) };
                p.Box.PasswordChanged += (_, _) => Set(f, p.Password, false);
                return p;
            }
            case "number":
            {
                var text = cur is double d ? Json.FormatNumber(d) : cur != null ? Json.AsString(cur) : f.Default is double dd ? Json.FormatNumber(dd) : "";
                var t = new Field(text, Placeholder(f)) { Width = 140 };
                t.Changed += x =>
                {
                    var s = x.Trim();
                    if (s.Length == 0)
                    {
                        Config.Remove(f.Key);
                        Changed?.Invoke();
                    }
                    else if (double.TryParse(s, NumberStyles.Float, CultureInfo.InvariantCulture, out var n)) Set(f, n, false);
                    else Set(f, s, false);
                };
                return K.Left(t);
            }
            default:
            {
                var ph = IsSet(f) ? L.T("notify.secretKept") : f.Placeholder.Length > 0 ? f.Placeholder : f.Default != null ? Json.AsString(f.Default) : "";
                var t = new Field(Json.AsString(cur), ph);
                t.Changed += x => Set(f, x, false);
                return t;
            }
        }
    }

    private void Set(FormField f, object? v, bool rebuild)
    {
        Config[f.Key] = v;
        if (f.Secret && v is string s && s.Length > 0) Clear.Remove(f.Key);
        Changed?.Invoke();
        // 别的字段依赖这个字段的取值（show_if）时重新排
        if (rebuild && fields.Any(x => x.ShowIf.ContainsKey(f.Key))) Ui.Post(Build);
    }

    private void ClearSecret(FormField f)
    {
        Config.Remove(f.Key);
        if (!Clear.Contains(f.Key)) Clear.Add(f.Key);
        Changed?.Invoke();
        Build();
    }
}
