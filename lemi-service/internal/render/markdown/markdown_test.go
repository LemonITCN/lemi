package markdown

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
)

// 测试用的着色器：sql 代码块的第一个词标成 keyword。
func fakeHL(lang, code string) any {
	if lang != "sql" {
		return nil
	}
	n := strings.IndexAny(code, " \n")
	if n < 0 {
		n = len(code)
	}
	return [][]any{{0, n, "keyword"}}
}

func TestGolden(t *testing.T) {
	files, err := filepath.Glob("testdata/*.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("没有用例：%v", err)
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		blocks := Parse(string(src), fakeHL)
		got, err := json.MarshalIndent(blocks, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		golden.Assert(t, strings.TrimSuffix(f, ".md")+".json", append(got, '\n'))
	}
}

func parseJSON(t *testing.T, src string) string {
	t.Helper()
	b, err := json.Marshal(Parse(src, nil))
	if err != nil {
		t.Fatal(err)
	}
	// json.Marshal 把 < > & 转义成 < 等，比较时还原，用例好读
	bs := `\`
	return strings.NewReplacer(bs+"u003c", "<", bs+"u003e", ">", bs+"u0026", "&").Replace(string(b))
}

const id = "01m8c0j6w5x0r1pbq2n3k4h5g6"

// 与网页版 markdown.test.ts 的 splitBlocks 用例逐条对照。
func TestSplitBlocksFromWeb(t *testing.T) {
	got := parseJSON(t, "前文\n\n```lemi-chart "+id+"```\n\n后文")
	want := `[{"t":"p","inl":[{"t":"text","s":"前文"}]},{"t":"lemi","kind":"chart","id":"` + id + `","caption":""},{"t":"p","inl":[{"t":"text","s":"后文"}]}]`
	if got != want {
		t.Fatalf("切出完整的引用块：\n%s", got)
	}
	got = parseJSON(t, "```lemi-table "+id+"\n各城市用户数\n```")
	if want := `[{"t":"lemi","kind":"table","id":"` + id + `","caption":"各城市用户数"}]`; got != want {
		t.Fatalf("多行形式带说明：%s", got)
	}
	for _, tail := range []string{"`", "``", "```", "```le", "```lemi-", "```lemi-ch", "```lemi-chart", "```lemi-chart ", "```lemi-chart 01", "```lemi-chart 01m8c0j6w5"} {
		got := parseJSON(t, "统计如下：\n\n"+tail)
		if got != `[{"t":"p","inl":[{"t":"text","s":"统计如下："}]}]` {
			t.Errorf("流式输出中最后一行是半截引用块时先不显示 %q：%s", tail, got)
		}
	}
	if got := parseJSON(t, "```lemi-chart "+id); got != `[{"t":"lemi","kind":"chart","id":"`+id+`","caption":""}]` {
		t.Fatalf("最后一行已经是完整 ID：%s", got)
	}
	if got := parseJSON(t, "```lemi-chart 01ab```"); got != `[{"t":"lemi","kind":"chart","id":"01ab","caption":""}]` {
		t.Fatalf("最后一行已闭合：%s", got)
	}
	if got := parseJSON(t, "```lemi-diagram 01QQQ\n```\n"); got != `[{"t":"lemi","kind":"diagram","id":"01qqq","caption":""}]` {
		t.Fatalf("不是最后一行时短 ID 也照常切出：%s", got)
	}
	got = parseJSON(t, "```sql\nselect 1\n```\n```mermaid\ngraph TD\nA-->B\n```")
	if want := `[{"t":"code","lang":"sql","text":"select 1"},{"t":"mermaid","code":"graph TD\nA-->B"}]`; got != want {
		t.Fatalf("普通代码块与 mermaid 不受影响：%s", got)
	}
}

func TestInlineRules(t *testing.T) {
	cases := map[string]string{
		// 链接协议过滤：不允许的协议降级为文字（保留格式）
		"[x](javascript:alert(1)) [y](https://a.b/c) [**z**](/rel)": `[{"t":"p","inl":[{"t":"text","s":"x "},{"t":"a","href":"https://a.b/c","inl":[{"t":"text","s":"y"}]},{"t":"text","s":" "},{"t":"b","inl":[{"t":"text","s":"z"}]}]}]`,
		// HTML 原样当文字
		"<b>粗</b> <script>alert(1)</script>": `[{"t":"p","inl":[{"t":"text","s":"<b>粗</b> <script>alert(1)</script>"}]}]`,
		// 实体与转义
		"&lt;tag&gt; \\*a\\* &#20013;": `[{"t":"p","inl":[{"t":"text","s":"<tag> *a* 中"}]}]`,
		// 软换行转空格、硬换行转 br
		"a\nb  \nc\\\nd": `[{"t":"p","inl":[{"t":"text","s":"a b"},{"t":"br"},{"t":"text","s":"c"},{"t":"br"},{"t":"text","s":"d"}]}]`,
		// 图片降级为替代文字
		"![图 *一*](x.png)": `[{"t":"p","inl":[{"t":"text","s":"图 一"}]}]`,
		// 自动链接
		"见 https://a.b/c 和 x@y.io": `[{"t":"p","inl":[{"t":"text","s":"见 "},{"t":"a","href":"https://a.b/c","inl":[{"t":"text","s":"https://a.b/c"}]},{"t":"text","s":" 和 "},{"t":"a","href":"mailto:x@y.io","inl":[{"t":"text","s":"x@y.io"}]}]}]`,
		// 任务列表
		"- [x] 好\n- [ ] 坏\n- 普通": `[{"t":"ul","items":[{"blocks":[{"t":"p","inl":[{"t":"text","s":"好"}]}],"checked":true},{"blocks":[{"t":"p","inl":[{"t":"text","s":"坏"}]}],"checked":false},{"blocks":[{"t":"p","inl":[{"t":"text","s":"普通"}]}],"checked":null}]}]`,
		"":                       `[]`,
		// 中文标点、中文文字后面的网址与邮件也识别（同网页版 linkify-it），网址遇到中文或全角标点即结束
		"访问https://lemonit.cn/a。、www.example.com、someone@example.org。":       `[{"t":"p","inl":[{"t":"text","s":"访问"},{"t":"a","href":"https://lemonit.cn/a","inl":[{"t":"text","s":"https://lemonit.cn/a"}]},{"t":"text","s":"。、"},{"t":"a","href":"http://www.example.com","inl":[{"t":"text","s":"www.example.com"}]},{"t":"text","s":"、"},{"t":"a","href":"mailto:someone@example.org","inl":[{"t":"text","s":"someone@example.org"}]},{"t":"text","s":"。"}]}]`,
		"（见 https://a.b/wiki/X_(Y)）和 abchttps://no.link 与 `https://in.code`": `[{"t":"p","inl":[{"t":"text","s":"（见 "},{"t":"a","href":"https://a.b/wiki/X_(Y)","inl":[{"t":"text","s":"https://a.b/wiki/X_(Y)"}]},{"t":"text","s":"）和 abchttps://no.link 与 "},{"t":"code","s":"https://in.code"}]}]`,
		"**加粗里https://a.b/c。**":                                              `[{"t":"p","inl":[{"t":"b","inl":[{"t":"text","s":"加粗里"},{"t":"a","href":"https://a.b/c","inl":[{"t":"text","s":"https://a.b/c"}]},{"t":"text","s":"。"}]}]}]`,
	}
	for src, want := range cases {
		if got := parseJSON(t, src); got != want {
			t.Errorf("%q：\n得到 %s\n期望 %s", src, got, want)
		}
	}
}

func TestHighlighter(t *testing.T) {
	b, _ := json.Marshal(Parse("```SQL\nSELECT 1\n```\n\n```go\nx\n```", fakeHL))
	if string(b) != `[{"t":"code","lang":"sql","text":"SELECT 1","tokens":[[0,6,"keyword"]]},{"t":"code","lang":"go","text":"x"}]` {
		t.Fatalf("代码块着色（语言名转小写，不认识的语言不带 tokens）：%s", b)
	}
}
