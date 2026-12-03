package lang

import (
	"encoding/json"

	"math/rand"
	"os"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
)

// 与服务端、网页版共用的切分用例（Elasticsearch、MongoDB、Redis）：lang.split / lang.statement_at 必须与服务端
// 注册的切分器（sqlsplit.SplitLang，执行时用的就是它）切出同样的语句，偏移换成 UTF-16 后仍然对得上原文；
// 着色、补全、格式化用的本包移植（esSpans / mongoSpans / redisSpans，也是不带驱动时的退路）也要与服务端逐条相同。
// 驱动由 classify_test.go 空导入注册。

var sharedSplitCases = []struct{ lang, file, comment string }{
	{LangES, "../../driver/elasticsearch/testdata/devtools_cases.json", "# "},
	{LangMongo, "../../driver/mongodb/mshell/testdata/split_cases.json", "// "},
	{LangRedis, "../../driver/redis/testdata/split_cases.json", "# "},
}

type sharedCase struct {
	Name       string   `json:"name"`
	Input      string   `json:"input"`
	Statements []string `json:"statements"`
	StartLines []int    `json:"startLines"`
}

func TestSplitSharedDriverCases(t *testing.T) {
	for _, f := range sharedSplitCases {
		b, err := os.ReadFile(f.file)
		if err != nil {
			t.Fatal(err)
		}
		var cs []sharedCase
		if err := json.Unmarshal(b, &cs); err != nil {
			t.Fatalf("%s：%v", f.file, err)
		}
		if len(cs) < 20 {
			t.Fatalf("%s：用例太少：%d", f.file, len(cs))
		}
		if !sqlsplit.Registered(f.lang) {
			t.Fatalf("%s 的切分器没有注册", f.lang)
		}
		for _, c := range cs {
			name := f.lang + "/" + c.Name
			sts := Split(f.lang, c.Input)
			checkStatements(t, name, c.Input, sts, c.Statements)
			if c.StartLines != nil {
				for i, s := range sts {
					if i < len(c.StartLines) && lineOfU16(c.Input, s.Start) != c.StartLines[i] {
						t.Errorf("%s：第 %d 条起始行 %d，期望 %d", name, i, lineOfU16(c.Input, s.Start), c.StartLines[i])
					}
				}
			}
			checkLocalSplit(t, f.lang, c.Input)
			// 光标在每条语句的开头与结尾都取到这一条
			for i, s := range sts {
				for _, pos := range []int{s.Start, s.End} {
					a, e, ok := StatementAt(f.lang, c.Input, pos)
					if !ok || a != s.Start || e != s.End {
						t.Errorf("%s：光标 %d 取到 %d..%d，期望第 %d 条 %d..%d", name, pos, a, e, i, s.Start, s.End)
					}
				}
			}
			// 前面加一行带中文与表情的注释：语句不变，UTF-16 偏移跟着后移
			pre := f.comment + "中文😀\n"
			checkStatements(t, name+"（前置注释）", pre+c.Input, Split(f.lang, pre+c.Input), c.Statements)
			checkLocalSplit(t, f.lang, pre+c.Input)
		}
	}
}

// localSpans 是本包自己的切分（着色、补全、格式化用的同一套）。
func localSpans(lang, text string) []span {
	switch lang {
	case LangES:
		return esSpans(text)
	case LangMongo:
		return mongoSpans(text)
	case LangRedis:
		return redisSpans(text)
	}
	return nil
}

// checkLocalSplit 本包的切分与服务端注册的切分器逐条相同（字节偏移）。
func checkLocalSplit(t *testing.T, lang, text string) {
	t.Helper()
	server := sqlsplit.SplitLang(lang, text)
	local := localSpans(lang, text)
	same := len(server) == len(local)
	for i := 0; same && i < len(server); i++ {
		same = int(server[i].StartOffset) == local[i].s && int(server[i].EndOffset) == local[i].e
	}
	if !same {
		want := make([]string, len(server))
		for i, s := range server {
			want[i] = s.Text
		}
		got := make([]string, len(local))
		for i, s := range local {
			got[i] = text[s.s:s.e]
		}
		t.Errorf("%s：本包切分与服务端不一致\n输入 %q\n本包 %q\n服务端 %q", lang, text, got, want)
	}
}

// 用各语言里容易出边界情况的片段随机拼文本，本包的切分与服务端逐条对拍（固定种子，结果可复现）。
func TestLocalSplitMatchesServerRandom(t *testing.T) {
	frags := map[string][]string{
		LangES: {"GET ", "post ", "PUT\t", "DELETE", "GETX ", "HEAD", "a/_search", "_bulk", "{", "}", "[", "]", ":", ",", "\"", `"""`,
			"#", "//", "/*", "*/", " ", "\t", "\n", "\n", "\r\n", "x", "1", "中文", "😀", "　"},
		LangRedis: {"SET ", "GET", "hset", " ", "\t", "\n", "\n", "\r\n", "\\", "\\\n", "\\\r\n", "'", "\"", "\\'", "\\\"", "#", "a", "1",
			"中文", "😀", "\f", "\v"},
		LangMongo: {"db.a.find()", "db", ".", "?.", "?", ":", "+", "++", "-", "=", "&&", "(", ")", "{", "}", "[", "]", ",", ";", "'", "\"",
			"`", "//", " ", "\t", "\n", "\n", "\r\n", "x", "1", ".5", "中文", "😀"},
	}
	rng := rand.New(rand.NewSource(20261203))
	for _, lang := range []string{LangES, LangRedis, LangMongo} {
		fs := frags[lang]
		for n := 0; n < 3000; n++ {
			var b strings.Builder
			for k := rng.Intn(24); k >= 0; k-- {
				b.WriteString(fs[rng.Intn(len(fs))])
			}
			checkLocalSplit(t, lang, b.String())
			if t.Failed() {
				return
			}
		}
	}
}

// lineOfU16 是 UTF-16 偏移所在的行号（从 1 起）。
func lineOfU16(src string, pos int) int {
	units := utf16.Encode([]rune(src))
	if pos > len(units) {
		pos = len(units)
	}
	return strings.Count(string(utf16.Decode(units[:pos])), "\n") + 1
}
