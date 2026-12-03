package desktop

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
)

// cjkRe 中文字符与全角、中文标点（英文界面里也不该出现「：」「（」这类标点）。
var cjkRe = regexp.MustCompile(`[\p{Han}\x{3000}-\x{303F}\x{FF00}-\x{FFEF}]`)

// verbsRe 格式动词（不含 %%）。
var verbsRe = regexp.MustCompile(`%(\[\d+\])?[-+# 0]*\d*(\.\d+)?[a-zA-Z]`)

// codeMessages 本包代码里 Tf、Errf、badRequest 的中文格式串，以及函数里带中文的 errors.New / fmt.Errorf（应该改用 Tf）。
func codeMessages(t *testing.T) (formats map[string]string, raw []string) {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	formats = map[string]string{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		// 包级的哨兵错误（errors.Is 比较用，不给界面看）允许中文
		allowed := map[ast.Node]bool{}
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.VAR {
				for _, s := range g.Specs {
					for _, v := range s.(*ast.ValueSpec).Values {
						allowed[v] = true
					}
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			lit := func(i int) (string, bool) {
				if i < 0 || i >= len(call.Args) {
					return "", false
				}
				b, ok := call.Args[i].(*ast.BasicLit)
				if !ok || b.Kind != token.STRING {
					return "", false
				}
				s, err := strconv.Unquote(b.Value)
				return s, err == nil
			}
			pos := fset.Position(call.Pos()).String()
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				idx := -1
				switch fn.Name {
				case "Tf", "badRequest":
					idx = 0
				case "Errf":
					idx = 1
				}
				if s, ok := lit(idx); ok && cjkRe.MatchString(s) {
					formats[s] = pos
				}
			case *ast.SelectorExpr:
				if x, ok := fn.X.(*ast.Ident); ok && ((x.Name == "errors" && fn.Sel.Name == "New") || (x.Name == "fmt" && fn.Sel.Name == "Errorf")) {
					if s, ok := lit(0); ok && cjkRe.MatchString(s) && !allowed[call] {
						raw = append(raw, pos+"："+s)
					}
				}
			}
			return true
		})
	}
	return formats, raw
}

// TestMessagesHaveEnglish 核心自己产生的中文说明都有英文：每个中文格式串都在 enMessages 里，英文里没有中文，
// 动词个数不多于中文（英文可以省掉细节）、顺序一致；函数里不用带中文的 errors.New / fmt.Errorf（改用 Tf）。
func TestMessagesHaveEnglish(t *testing.T) {
	formats, raw := codeMessages(t)
	for _, r := range raw {
		t.Errorf("改用 Tf 才能按界面语言给出：%s", r)
	}
	var missing []string
	for f, pos := range formats {
		en, ok := enMessages[f]
		if !ok {
			missing = append(missing, strconv.Quote(f)+" // "+pos)
			continue
		}
		if cjkRe.MatchString(en) {
			t.Errorf("英文里有中文：%q → %q", f, en)
		}
		zv, ev := verbsRe.FindAllString(f, -1), verbsRe.FindAllString(en, -1)
		if len(ev) > 0 && strings.Join(zv, ",") != strings.Join(ev, ",") && !strings.Contains(en, "%[") {
			t.Errorf("英文的格式动词与中文不一致：%q（%v）→ %q（%v）", f, zv, en, ev)
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("缺少英文：%s", m)
	}
	// 表里多余的（代码里已经不用的）
	for f := range enMessages {
		if _, ok := formats[f]; !ok && !strings.HasPrefix(f, "检查新版本失败") {
			t.Errorf("enMessages 里的 %q 代码里没有用到", f)
		}
	}
}

// TestNoStrayChinese 代码里的中文字面量只能出现在可本地化或不给界面看的地方：Tf / Errf / badRequest 的格式串、日志、
// 命令行帮助、文案表的缺省值、包级的变量与常量（哨兵错误、匹配用的正则）；自测数据（selftest.go）另有中英两套。
func TestNoStrayChinese(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	logMethods := map[string]bool{"Debug": true, "Info": true, "Warn": true, "Error": true}
	flagMethods := map[string]bool{"StringVar": true, "Var": true, "String": true, "Bool": true, "Int": true}
	allowedCall := func(call *ast.CallExpr) bool {
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			return fn.Name == "Tf" || fn.Name == "Errf" || fn.Name == "badRequest"
		case *ast.SelectorExpr:
			switch {
			case logMethods[fn.Sel.Name]:
				if x, ok := fn.X.(*ast.SelectorExpr); ok && x.Sel.Name == "log" {
					return true
				}
				if x, ok := fn.X.(*ast.Ident); ok && x.Name == "log" {
					return true
				}
			case fn.Sel.Name == "logf" || fn.Sel.Name == "text":
				return true
			case flagMethods[fn.Sel.Name]:
				x, ok := fn.X.(*ast.Ident)
				return ok && x.Name == "fs"
			}
		}
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "selftest.go" || name == "i18n_en.go" || name == "tz_windows_zones.go" {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil || !cjkRe.MatchString(s) {
				return true
			}
			if g, ok := stack[1].(*ast.GenDecl); ok && (g.Tok == token.VAR || g.Tok == token.CONST) {
				return true // 包级
			}
			for i := len(stack) - 2; i >= 0; i-- {
				if call, ok := stack[i].(*ast.CallExpr); ok {
					if allowedCall(call) {
						return true
					}
					break
				}
			}
			t.Errorf("%s：%q 界面里会原样显示中文（改用 Tf / Errf / badRequest）", fset.Position(lit.Pos()), s)
			return true
		})
	}
}

// TestAccountErrorsEnglish 内核口令规则（auth.CheckPasswordPolicy）的每种说明都能换成英文：内核改了说明时这里会失败。
func TestAccountErrorsEnglish(t *testing.T) {
	cases := []struct{ pw, user string }{
		{"short1!", "boss"},                  // 太短
		{strings.Repeat("ab1", 100), "boss"}, // 太长
		{"administrator1!", "administrator"}, // 与用户名相似
		{"000777fffa", "boss"},               // 常见弱口令
		{"%%%%%%%%%%%%", "boss"},             // 全是同一个字符
		{"lemiqwxzvbnmk", "boss"},            // 只有一类字符
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		err := auth.CheckPasswordPolicy(tc.pw, tc.user)
		if err == nil {
			t.Fatalf("%q 应不符合口令规则", tc.pw)
		}
		en := accountErrT(err).In("en")
		if cjkRe.MatchString(en) {
			t.Errorf("%q：%v 没有英文（%s）", tc.pw, err, en)
		}
		seen[en] = true
	}
	if len(seen) != len(cases) {
		t.Fatalf("每种情况应各有一条说明：%v", seen)
	}
	if got := accountErrT(errors.New("unknown 说明")).In("en"); got != "unknown 说明" {
		t.Fatalf("不认识的说明原样：%q", got)
	}
}

func TestTLocalize(t *testing.T) {
	old := enMessages
	defer func() { enMessages = old }()
	enMessages = map[string]string{"下载 %s 失败：%v": "Downloading %s failed: %v", "内层：%s": "inner: %s", "只有中文的细节：%v": "No detail"}
	inner := Tf("内层：%s", "x")
	tt := Tf("下载 %s 失败：%v", "a.zip", inner)
	if tt.In(langZH) != "下载 a.zip 失败：内层：x" || tt.In("en") != "Downloading a.zip failed: inner: x" {
		t.Fatalf("渲染：%q / %q", tt.In(langZH), tt.In("en"))
	}
	if got := Tf("只有中文的细节：%v", "详情").In("en"); got != "No detail" {
		t.Fatalf("没有动词的英文不填参数：%q", got)
	}
	if got := Tf("没有英文的").In("en"); got != "没有英文的" {
		t.Fatalf("没有英文时用中文：%q", got)
	}
	e := Errf(CodeIOError, "下载 %s 失败：%v", "b", inner)
	if e.Message != "下载 b 失败：内层：x" || e.localized("en").Message != "Downloading b failed: inner: x" || e.Message != "下载 b 失败：内层：x" {
		t.Fatalf("错误的本地化不改原来的值：%q / %q", e.Message, e.localized("en").Message)
	}
	server := &Error{Code: "not_found", Message: "连接不存在"}
	if server.localized("en").Message != "连接不存在" {
		t.Fatal("服务端的错误原样转发")
	}
	ex := &Error{Code: CodeTLSUntrusted, Message: "x", Extra: map[string]any{"reason": Tf("内层：%s", "y"), "n": 1}}
	l := ex.localized("en")
	if l.Extra.(map[string]any)["reason"] != "inner: y" || ex.Extra.(map[string]any)["reason"] == "inner: y" {
		t.Fatalf("extra 里的说明：%v", l.Extra)
	}
	if text(Tf("内层：%s", "z"), "en") != "inner: z" || asT(server).In("en") != "连接不存在" {
		t.Fatal("text / asT")
	}
}
