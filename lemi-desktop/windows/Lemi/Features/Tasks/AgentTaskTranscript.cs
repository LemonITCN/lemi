using System.Windows;
using System.Windows.Controls;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 一次运行的完整对话（只读，网页版 MessageList.vue）：用户消息、回复正文（Markdown 原生渲染，图表 / 结果表 / 图引用块按 ID 现取）、
/// 思考过程（可展开）、工具调用卡片（与 AI 面板相同的 ToolCard，计划清单 todo_write 不显示）、错误。工具调用与结果的配对用 AgentStore.Items()。
/// </summary>
internal sealed class AgentTaskTranscript : StackPanel
{
    private static readonly HashSet<string> HiddenTools = new() { "todo_write" };

    public AgentTaskTranscript(string server, string ws, List<JObj> messages)
    {
        // AgentStore 只用来配对消息（不订阅任何事件）；ToolCard 用它取服务器
        var st = new AgentStore(server, ws) { Messages = messages };
        foreach (var it in st.Items())
        {
            var el = Build(st, it);
            if (el != null) Children.Add(el);
        }
    }

    private static FrameworkElement? Build(AgentStore st, AgentItem it)
    {
        switch (it.Kind)
        {
            case "user":
            {
                var t = K.Selectable(it.Text, 12.5, TK.Text);
                var b = K.Box(t, TK.AccentSoft, 10, null, new Thickness(12, 8, 12, 8));
                b.HorizontalAlignment = HorizontalAlignment.Right;
                b.MaxWidth = 560;
                b.Margin = new Thickness(40, 6, 0, 10);
                return b;
            }
            case "text":
            {
                var md = new MarkdownView { Server = st.Server, LemiBlock = blk => LemiBlock(st.Server, blk) };
                md.SetMarkdown(it.Text);
                md.Margin = new Thickness(0, 2, 0, 10);
                return md;
            }
            case "reasoning":
                return new AgentTaskReasoning(it.Text);
            case "tool":
                if (it.Call == null || HiddenTools.Contains(it.Call.Str("name"))) return null;
                return new ToolCard(st, it.Call, it.Result);
            default:
                return K.Margin(K.Row(6, K.Top(K.Icon("error", 14, TK.Danger)), K.Grow(K.Error(it.Text))), 0, 2, 0, 10);
        }
    }

    /// <summary>引用块（聊天与任务结果里按 ID 现取，同网页版 LemiBlock 的实时模式）</summary>
    public static FrameworkElement? LemiBlock(string server, JObj blk)
    {
        var id = blk.Str("id");
        if (id.Length == 0) return null;
        var caption = blk.Str("caption");
        return blk.Str("kind") switch
        {
            "chart" => ReportsModule.WithCaption(new ChartBlock(server, id), caption),
            "diagram" => ReportsModule.WithCaption(new DiagramBlock(server, id, ""), caption),
            "table" => new ResultTableBlock(server, id, caption),
            _ => null,
        };
    }
}

/// <summary>思考过程（默认收起，点开查看）</summary>
internal sealed class AgentTaskReasoning : Border
{
    private readonly TextBlock text = K.Text("", 12, TK.Text3, wrap: true);
    private readonly Btn head;
    private bool open;

    public AgentTaskReasoning(string t)
    {
        text.Text = t;
        text.Margin = new Thickness(18, 0, 0, 0);
        head = new Btn { Padding = new Thickness(0, 2, 0, 2), NormalKey = null, HoverKey = null, PressedKey = null, HorizontalAlignment = HorizontalAlignment.Left };
        head.Click += () =>
        {
            open = !open;
            Render();
        };
        Child = K.Col(4, head, text);
        Margin = new Thickness(0, 0, 0, 8);
        Render();
    }

    private void Render()
    {
        head.Child = K.Row(6, K.Icon("sparkle", 13, TK.Text3), K.Text(L.T("agent.thought"), 12, TK.Text3), K.Icon(open ? "chevron-up" : "chevron-down", 11, TK.Text3));
        text.Visibility = open ? Visibility.Visible : Visibility.Collapsed;
    }
}
