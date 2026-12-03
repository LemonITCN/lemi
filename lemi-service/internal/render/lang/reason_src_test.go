package lang

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// 服务端分类器（internal/sqlclass 与各驱动）里给用户看的原因都要有英文：这里按语法树收集源码里的原因字面量，
// 逐条检查 Reason(…, "en") 能翻出来。服务端新加了原因而这里没有翻译时测试失败。

// reasonSources 是分类器的源文件（相对 lemi-service）。
var reasonSources = []string{
	"internal/sqlclass/sqlclass.go",
	"internal/sqlclass/postgres.go",
	"internal/driver/mongodb/mshell/classify.go",
	"internal/driver/elasticsearch/classify.go",
	"internal/driver/redis/classify.go",
	"internal/driver/redis/commands.go",
}

var hanRe = regexp.MustCompile(`\p{Han}`)

// reasonFields 是放原因的字段 / 键名。
var reasonFields = map[string]bool{"Dangerous": true, "Confirm": true, "Forbidden": true, "danger": true, "confirm": true, "forbidden": true,
	"Reason": true}

// collectReasons 收集一个源文件里的原因字面量（含中文的字符串）：赋给原因字段的、复合字面量里原因键的值、
// .danger(级别, 原因) 的第二个参数、名字以 reason 开头的常量、值是字符串的 map 字面量里的值（mshell 的 forbiddenKeys 等）。
// 拼接出来的原因只收集常量部分（翻译时按模板匹配）。
func collectReasons(t *testing.T, path string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var out []string
	addLit := func(e ast.Expr) {
		var lits []*ast.BasicLit
		var walk func(e ast.Expr) bool // 返回是否是单个字面量
		walk = func(e ast.Expr) bool {
			switch x := e.(type) {
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					lits = append(lits, x)
					return true
				}
			case *ast.BinaryExpr:
				walk(x.X)
				walk(x.Y)
			case *ast.ParenExpr:
				return walk(x.X)
			}
			return false
		}
		single := walk(e)
		for _, l := range lits {
			s, err := strconv.Unquote(l.Value)
			if err != nil || !hanRe.MatchString(s) {
				continue
			}
			if !single {
				s = "…" + s + "…" // 拼接的一部分：按模板检查
			}
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			// 返回原因的小函数（pgForbiddenFunc 等）：收集它 return 的字面量
			if low := strings.ToLower(x.Name.Name); x.Body != nil && (strings.Contains(low, "forbidden") || strings.Contains(low, "reason")) {
				ast.Inspect(x.Body, func(m ast.Node) bool {
					if r, ok := m.(*ast.ReturnStmt); ok {
						for _, e := range r.Results {
							addLit(e)
						}
					}
					return true
				})
			}
		case *ast.AssignStmt:
			// info.Dangerous = "…"；info.Confirm, info.Dangerous = a, b 按位置对应
			for i, lhs := range x.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && reasonFields[sel.Sel.Name] && i < len(x.Rhs) {
					addLit(x.Rhs[i])
				}
			}
		case *ast.KeyValueExpr:
			if id, ok := x.Key.(*ast.Ident); ok && reasonFields[id.Name] {
				addLit(x.Value)
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "danger" && len(x.Args) == 2 {
				addLit(x.Args[1])
			}
		case *ast.ValueSpec:
			for i, name := range x.Names {
				if strings.HasPrefix(strings.ToLower(name.Name), "reason") && i < len(x.Values) {
					addLit(x.Values[i])
				}
				if name.Name == "jsForbidden" && i < len(x.Values) {
					addLit(x.Values[i])
				}
			}
		case *ast.CompositeLit:
			if mt, ok := x.Type.(*ast.MapType); ok {
				if v, ok := mt.Value.(*ast.Ident); ok && v.Name == "string" {
					for _, el := range x.Elts {
						if kv, ok := el.(*ast.KeyValueExpr); ok {
							addLit(kv.Value)
						}
					}
				}
			}
		}
		return true
	})
	sort.Strings(out)
	return out
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for d := dir; d != filepath.Dir(d); d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
	}
	t.Fatal("找不到 lemi-service 根目录")
	return ""
}

func TestReasonsTranslated(t *testing.T) {
	root := repoRoot(t)
	total := 0
	for _, rel := range reasonSources {
		for _, zh := range collectReasons(t, filepath.Join(root, rel)) {
			total++
			if strings.HasPrefix(zh, "…") {
				// 拼接原因的常量部分：只要求模板能认出来（用一个示例值填空）
				sample := strings.Trim(zh, "…")
				if !reasonTemplateKnown(sample) {
					t.Errorf("%s：拼接的原因片段 %q 没有英文模板", rel, sample)
				}
				continue
			}
			if en := Reason(zh, "en"); hanRe.MatchString(en) {
				t.Errorf("%s：原因 %q 没有英文", rel, zh)
			}
		}
	}
	if total < 100 {
		t.Fatalf("只收集到 %d 条原因，收集规则可能失效", total)
	}
}
