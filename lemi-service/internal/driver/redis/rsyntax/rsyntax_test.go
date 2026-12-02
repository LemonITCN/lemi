package rsyntax

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"math/rand"
	"os"
	"reflect"
	"testing"
)

type splitCase struct {
	Name       string     `json:"name"`
	Input      string     `json:"input"`
	Statements []string   `json:"statements"`
	StartLines []int      `json:"startLines"`
	Args       [][]string `json:"args"`
	ArgsHex    [][]string `json:"argsHex"`
	Error      bool       `json:"error"`
}

// 与前端 src/drivers/redis/syntax.test.ts 共用的用例。
func TestSplitCases(t *testing.T) {
	raw, err := os.ReadFile("../testdata/split_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []splitCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 30 {
		t.Fatalf("用例太少：%d", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := Split(c.Input)
			var texts []string
			for _, s := range got {
				texts = append(texts, s.Text)
				if c.Input[s.StartOffset:s.EndOffset] != s.Text {
					t.Fatalf("偏移不对：%+v", s)
				}
			}
			if texts == nil {
				texts = []string{}
			}
			want := c.Statements
			if want == nil {
				want = []string{}
			}
			if !reflect.DeepEqual(texts, want) {
				t.Fatalf("切分不对：\n得到 %q\n应为 %q", texts, want)
			}
			if c.StartLines != nil {
				var lines []int
				for _, s := range got {
					lines = append(lines, s.StartLine)
				}
				if !reflect.DeepEqual(lines, c.StartLines) {
					t.Fatalf("行号不对：%v 应为 %v", lines, c.StartLines)
				}
			}
			if c.Error {
				failed := false
				for _, s := range got {
					if _, err := Parse(s.Text); err != nil {
						failed = true
					}
				}
				if !failed {
					t.Fatal("应该解析失败")
				}
			}
			for i, want := range c.Args {
				args, err := Parse(got[i].Text)
				if err != nil {
					t.Fatalf("第 %d 条解析失败：%v", i+1, err)
				}
				gs := make([]string, len(args))
				for j, a := range args {
					gs[j] = string(a)
				}
				if !reflect.DeepEqual(gs, want) {
					t.Fatalf("第 %d 条参数不对：%q 应为 %q", i+1, gs, want)
				}
			}
			for i, want := range c.ArgsHex {
				args, err := Parse(got[i].Text)
				if err != nil {
					t.Fatalf("第 %d 条解析失败：%v", i+1, err)
				}
				gs := make([]string, len(args))
				for j, a := range args {
					gs[j] = hex.EncodeToString(a)
				}
				if !reflect.DeepEqual(gs, want) {
					t.Fatalf("第 %d 条参数不对：%v 应为 %v", i+1, gs, want)
				}
			}
		})
	}
}

func TestTerminated(t *testing.T) {
	got := Split("PING\nPING")
	if len(got) != 2 || !got[0].Terminated || got[1].Terminated {
		t.Fatalf("Terminated 不对：%+v", got)
	}
}

// 任意字节写成参数文本再解析回来，必须逐字节相同。
func TestQuoteRoundTrip(t *testing.T) {
	samples := [][]byte{{}, []byte("plain"), []byte("with space"), []byte(`q"uote`), []byte(`back\slash`), []byte("it's"), []byte("中文 键"),
		[]byte("\x00\x01\xff\xfe"), []byte("\n\r\t\a\b\x7f"), []byte("😀"), []byte(`"`), []byte(`\x41`), []byte("#notcomment")}
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 500; i++ {
		b := make([]byte, r.Intn(20))
		r.Read(b)
		samples = append(samples, b)
	}
	for _, b := range samples {
		text := Command([]byte("SET"), b, []byte("v"))
		args, err := Parse(text)
		if err != nil {
			t.Fatalf("%q 解析失败：%v", text, err)
		}
		if len(args) != 3 || !bytes.Equal(args[1], b) {
			t.Fatalf("往返不一致：%q → %q → %q", b, text, args)
		}
		// 切分不能把它拆开
		if st := Split(text); len(st) != 1 || st[0].Text != text {
			t.Fatalf("切分把 %q 拆开了：%+v", text, st)
		}
	}
}

func TestKeyCodec(t *testing.T) {
	cases := map[string]string{
		"user:1":        "user:1",
		"用户:1":          "用户:1",
		"":              `""`,
		" a":            `" a"`,
		"a ":            `"a "`,
		"a b":           "a b",
		`"q"`:           `"\"q\""`,
		"a\nb":          `"a\nb"`,
		"\xff\x00abc":   `"\xff\x00abc"`,
		`back\slash`:    `back\slash`,
		"tab\there":     `"tab\there"`,
		"a*b":           "a*b",
		`"`:             `"\""`,
		"x\"":           "x\"",
		"😀":             "😀",
		"\x7f":          `"\x7f"`,
		`"unterminated`: `"\"unterminated"`,
	}
	for raw, want := range cases {
		if got := EncodeKey([]byte(raw)); got != want {
			t.Fatalf("编码 %q 得到 %q，应为 %q", raw, got, want)
		}
		if got := DecodeKey(want); string(got) != raw {
			t.Fatalf("解码 %q 得到 %q，应为 %q", want, got, raw)
		}
	}
	r := rand.New(rand.NewSource(2))
	for i := 0; i < 2000; i++ {
		b := make([]byte, r.Intn(12))
		r.Read(b)
		if got := DecodeKey(EncodeKey(b)); !bytes.Equal(got, b) {
			t.Fatalf("往返不一致：%q", b)
		}
	}
	// 不是完整引号形式的文字原样
	for _, s := range []string{`"a" "b"`, `"a`, `a"`, `"a"b"`} {
		if got := string(DecodeKey(s)); got != s {
			t.Fatalf("%q 应原样解码，得到 %q", s, got)
		}
	}
}

func TestGlob(t *testing.T) {
	cases := []struct {
		p, s string
		ok   bool
	}{
		{"*", "", true}, {"*", "abc", true}, {"user:*", "user:1", true}, {"user:*", "users", false},
		{"h?llo", "hello", true}, {"h?llo", "hllo", false}, {"h[ae]llo", "hallo", true}, {"h[ae]llo", "hillo", false},
		{"h[^e]llo", "hallo", true}, {"h[^e]llo", "hello", false}, {"h[a-b]llo", "hbllo", true}, {"h[b-a]llo", "hallo", true},
		{`a\*b`, "a*b", true}, {`a\*b`, "axb", false}, {"**a", "xa", true}, {"*a*b*c*", "xaybzc", true}, {"*a*b*c*", "xaybz", false},
		{"[[]", "[", true}, {`[\]]`, "]", true}, {"a\\", "a\\", true}, {"", "", true}, {"", "a", false},
		{"*user*", "my_user_1", true},
	}
	for _, c := range cases {
		if got := Match([]byte(c.p), []byte(c.s)); got != c.ok {
			t.Fatalf("Match(%q, %q) = %v，应为 %v", c.p, c.s, got, c.ok)
		}
	}
	// 病态模式不会爆炸
	long := bytes.Repeat([]byte("a"), 5000)
	if Match([]byte("*a*a*a*a*a*a*a*a*a*a*a*a*a*a*b"), long) {
		t.Fatal("不应匹配")
	}
	ci := CaseInsensitiveContains("User")
	if string(ci) != "*[Uu][Ss][Ee][Rr]*" {
		t.Fatalf("包含模式不对：%s", ci)
	}
	for _, s := range []string{"user:1", "a:USER", "xUsEr"} {
		if !Match(ci, []byte(s)) {
			t.Fatalf("%s 应匹配", s)
		}
	}
	if Match(CaseInsensitiveContains("a*b"), []byte("axxb")) || !Match(CaseInsensitiveContains("a*b"), []byte("za*bz")) {
		t.Fatal("特殊字符应转义")
	}
	if string(GlobEscape([]byte(`a*b?[c]\`))) != `a\*b\?\[c\]\\` {
		t.Fatal("转义不对")
	}
	if !Match(append(GlobEscape([]byte("a*b:")), '*'), []byte("a*b:1")) || Match(append(GlobEscape([]byte("a*b:")), '*'), []byte("axb:1")) {
		t.Fatal("转义的前缀模式不对")
	}
}

func TestArgPreview(t *testing.T) {
	if got := ArgPreview([]byte("short"), 10); got != "short" {
		t.Fatal(got)
	}
	got := ArgPreview(bytes.Repeat([]byte("中"), 100), 10)
	if got != `"中中中"…(共 300 字节)` {
		t.Fatalf("截断不对：%s", got)
	}
}
