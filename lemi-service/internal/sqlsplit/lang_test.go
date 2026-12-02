package sqlsplit

import (
	"reflect"
	"testing"
)

func TestSplitLangDispatch(t *testing.T) {
	// 内置的两种 SQL 方言与 Split 完全一致
	src := "SELECT 1; -- c\nSELECT 'a;b';"
	if got, want := texts(SplitLang("sql:mysql", src)), texts(Split(src, MySQL)); !reflect.DeepEqual(got, want) {
		t.Fatalf("sql:mysql 应与 Split 一致：%v %v", got, want)
	}
	if got := texts(SplitLang("sql:sqlite", "CREATE TRIGGER t AFTER INSERT ON x BEGIN SELECT 1; END; SELECT 2")); len(got) != 2 {
		t.Fatalf("sql:sqlite 应识别触发器体：%v", got)
	}
	// 没有注册的 sql:<方言> 交给 Split（方言实现在本包里时不必另外注册）
	if got := texts(SplitLang("sql:postgres", "SELECT 1; SELECT 2")); len(got) != 2 {
		t.Fatalf("没注册的 SQL 方言应走 Split：%v", got)
	}
	// 没有注册的其他语言整段一条
	if got := texts(SplitLang("unknown-lang", "  a;\nb  ")); !reflect.DeepEqual(got, []string{"a;\nb"}) {
		t.Fatalf("未知语言应整段一条：%v", got)
	}
	if SplitLang("unknown-lang", "  \n ") != nil {
		t.Fatal("全是空白应返回空")
	}
	// 注册新语言后按它切分
	RegisterLanguage("test-lines", func(text string) []Statement { return Lines(text, "#") })
	if !Registered("test-lines") || Registered("nope") {
		t.Fatal("Registered 不对")
	}
	got := SplitLang("test-lines", "SET a \"x\ny\"\n\n# 注释\n  GET a  \nHSET h f \\\n  v\n")
	want := []string{"SET a \"x\ny\"", "GET a", "HSET h f \\\n  v"}
	if !reflect.DeepEqual(texts(got), want) {
		t.Fatalf("按行切分不对：%q", texts(got))
	}
	if got[1].StartLine != 5 || src[0:0] != "" {
		t.Fatalf("行号不对：%+v", got[1])
	}
	text := "SET a \"x\ny\"\n\n# 注释\n  GET a  \nHSET h f \\\n  v\n"
	for _, st := range got {
		if text[st.StartOffset:st.EndOffset] != st.Text {
			t.Fatalf("偏移不对：%+v", st)
		}
	}
}
