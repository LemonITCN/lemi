using System.Windows;
using System.Windows.Controls;
using System.Windows.Input;
using System.Windows.Media;
using ICSharpCode.AvalonEdit;
using TK = Lemi.Theme.K;

namespace Lemi;

/// <summary>
/// 报告正文的 Markdown 编辑器（AvalonEdit）：等宽字体、自动换行、没有内容时显示占位说明；颜色跟随主题。
/// 插入引用块时单独成段（前后留空行），插入后光标停在块后面。
/// </summary>
internal sealed class ReportMarkdownEditor : Grid
{
    public readonly TextEditor Editor = new();
    private readonly TextBlock placeholder;
    public event Action? TextChanged;

    public ReportMarkdownEditor(string text, string placeholderText)
    {
        Children.Add(Editor);
        placeholder = K.Text(placeholderText, 12.5, TK.Text3, wrap: true);
        placeholder.IsHitTestVisible = false;
        placeholder.VerticalAlignment = VerticalAlignment.Top;
        placeholder.Margin = new Thickness(25, 18, 24, 0);
        Children.Add(placeholder);

        Editor.Text = text;
        Editor.WordWrap = true;
        Editor.ShowLineNumbers = false;
        Editor.Options.EnableHyperlinks = false;
        Editor.Options.EnableEmailHyperlinks = false;
        Editor.Options.HighlightCurrentLine = false;
        Editor.Options.AllowScrollBelowDocument = false;
        Editor.Options.ConvertTabsToSpaces = true;
        Editor.Options.IndentationSize = 2;
        Editor.Options.EnableTextDragDrop = true;
        Editor.HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled;
        Editor.VerticalScrollBarVisibility = ScrollBarVisibility.Auto;
        Editor.Padding = new Thickness(22, 16, 22, 16);
        Editor.FontSize = 13;
        Editor.SetResourceReference(TextEditor.FontFamilyProperty, TK.MonoFont);
        AutomationProperties2.SetName(Editor, L.T("reports.title"));
        Editor.TextChanged += (_, _) =>
        {
            placeholder.Visibility = Editor.Document.TextLength == 0 ? Visibility.Visible : Visibility.Collapsed;
            TextChanged?.Invoke();
        };
        placeholder.Visibility = text.Length == 0 ? Visibility.Visible : Visibility.Collapsed;
        ApplyTheme();
        Theme.Changed.Watch(this, ApplyTheme);
    }

    public string Text
    {
        get => Editor.Text;
        set => Editor.Document.Text = value;
    }

    public void FocusEditor() => Ui.Post(() =>
    {
        Editor.Focus();
        Keyboard.Focus(Editor.TextArea);
    }, System.Windows.Threading.DispatcherPriority.Input);

    private void ApplyTheme()
    {
        Editor.Background = Theme.BrushOf(Theme.Bg);
        Editor.Foreground = Theme.BrushOf(Theme.Text);
        Editor.TextArea.SelectionBrush = Theme.BrushOf(Colors2.WithAlpha(Theme.Accent, Theme.Dark ? 0.35 : 0.28));
        Editor.TextArea.SelectionForeground = null;
        Editor.TextArea.SelectionBorder = null;
        Editor.TextArea.SelectionCornerRadius = 2;
        Editor.TextArea.Caret.CaretBrush = Theme.BrushOf(Theme.Text);
        Editor.TextArea.TextView.CurrentLineBorder = new Pen(Brushes.Transparent, 0);
        Editor.TextArea.TextView.Redraw();
    }

    /// <summary>在光标处插入一段（引用块、代码块）：光标所在行是空行就放在这一行，否则放到这一行的后面；前后各留一个空行</summary>
    public void InsertBlock(string block)
    {
        var doc = Editor.Document;
        var line = doc.GetLineByOffset(Math.Min(Editor.CaretOffset, doc.TextLength));
        var lineText = doc.GetText(line);
        int at;
        string ins;
        if (lineText.Trim().Length == 0)
        {
            at = line.Offset;
            var prevBlank = line.LineNumber == 1 || doc.GetText(doc.GetLineByNumber(line.LineNumber - 1)).Trim().Length == 0;
            ins = (prevBlank ? "" : "\n") + block + "\n";
            if (line.EndOffset == doc.TextLength || line.NextLine != null && doc.GetText(line.NextLine).Trim().Length > 0) ins += "\n";
        }
        else
        {
            at = line.EndOffset;
            ins = "\n\n" + block + "\n";
            if (line.NextLine != null && doc.GetText(line.NextLine).Trim().Length > 0) ins += "\n";
        }
        doc.Insert(at, ins);
        Editor.CaretOffset = Math.Min(doc.TextLength, at + ins.Length);
        Editor.ScrollToLine(doc.GetLineByOffset(Editor.CaretOffset).LineNumber);
        FocusEditor();
    }
}
