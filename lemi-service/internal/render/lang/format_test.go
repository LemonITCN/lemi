package lang

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
)

func langOfFile(name string) string {
	switch {
	case strings.HasPrefix(name, "mysql-"):
		return LangMySQL
	case strings.HasPrefix(name, "postgres-"):
		return LangPostgres
	case strings.HasPrefix(name, "sqlite-"):
		return LangSQLite
	case strings.HasPrefix(name, "mongo-"):
		return LangMongo
	case strings.HasPrefix(name, "redis-"):
		return LangRedis
	case strings.HasPrefix(name, "es-"):
		return LangES
	case strings.HasPrefix(name, "json-"):
		return LangJSON
	}
	return ""
}

// sqlCode 返回 SQL 的有效记号（词转大写，空白、注释与分隔符去掉——空语句会被格式化去掉），用来断言格式化不改语义。
func sqlCode(src string, d dialect) []string {
	var out []string
	for _, t := range lexSQL(src, d) {
		s := src[t.s:t.e]
		switch t.k {
		case kWS, kLineComment, kBlockComment, kDelim:
			continue
		case kWord, kNumber:
			// 改过分隔符时 1e 这类片段可能被认成数字或词，文本相同即可
			s = strings.ToUpper(s)
		case kDirective:
			s = strings.TrimRight(s, " \t\r")
		}
		out = append(out, s)
	}
	return out
}

// sameRedisCommands 格式化前后按服务端 rsyntax 切分、解析出的命令相同（命令名与子命令不分大小写；解析出错的命令原文相同）。
func sameRedisCommands(a, b string) bool {
	sa, sb := rsyntax.Split(a), rsyntax.Split(b)
	if len(sa) != len(sb) {
		return false
	}
	for i := range sa {
		pa, ea := rsyntax.Parse(sa[i].Text)
		pb, eb := rsyntax.Parse(sb[i].Text)
		if (ea != nil) != (eb != nil) {
			return false
		}
		if ea != nil {
			if sa[i].Text != sb[i].Text {
				return false
			}
			continue
		}
		if len(pa) != len(pb) {
			return false
		}
		for j := range pa {
			if j < 2 && bytes.EqualFold(pa[j], pb[j]) || bytes.Equal(pa[j], pb[j]) {
				continue
			}
			return false
		}
	}
	return true
}

func sqlDialectOf(l string) dialect {
	switch l {
	case LangSQLite:
		return dSQLite
	case LangPostgres:
		return dPostgres
	}
	return dMySQL
}

func TestFormatGolden(t *testing.T) {
	files, _ := filepath.Glob("testdata/format/*.in")
	if len(files) == 0 {
		t.Fatal("没有格式化用例")
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".in")
		t.Run(name, func(t *testing.T) {
			in, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			l := langOfFile(name)
			out, err := Format(l, string(in), FormatOptions{})
			if err != nil {
				t.Fatal(err)
			}
			golden.Assert(t, strings.TrimSuffix(f, ".in")+".out", []byte(out))
			again, _ := Format(l, out, FormatOptions{})
			if again != out {
				t.Errorf("格式化不幂等：\n第一次：\n%s\n第二次：\n%s", out, again)
			}
			switch l {
			case LangMySQL, LangSQLite, LangPostgres:
				d := sqlDialectOf(l)
				a, b := sqlCode(string(in), d), sqlCode(out, d)
				if strings.Join(a, "\x00") != strings.Join(b, "\x00") {
					t.Errorf("格式化改变了语句：\n%q\n%q", a, b)
				}
			case LangMongo:
				if !sameJSTokens(string(in), out) {
					t.Errorf("格式化改变了 Mongo 语句")
				}
			case LangRedis:
				if !sameRedisCommands(string(in), out) {
					t.Errorf("格式化改变了 Redis 命令")
				}
			}
		})
	}
}

func TestFormatKeywordCase(t *testing.T) {
	src := "SELECT Id FROM Users WHERE Name = 'x'"
	low, _ := Format(LangMySQL, src, FormatOptions{KeywordCase: "lower"})
	if !strings.Contains(low, "select Id") || !strings.Contains(low, "from Users") || !strings.Contains(low, "'x'") {
		t.Fatalf("小写关键字：%q", low)
	}
	keep, _ := Format(LangMySQL, "select Id from Users", FormatOptions{KeywordCase: "preserve"})
	if !strings.HasPrefix(keep, "select Id") {
		t.Fatalf("保持原样：%q", keep)
	}
	// 表名与别名不改大小写（MySQL 在 Linux 上区分大小写）
	up, _ := Format(LangMySQL, "select status.name, comment from comment status where status.level = 1", FormatOptions{})
	if !strings.Contains(up, "FROM comment status") || !strings.Contains(up, "status.name") {
		t.Fatalf("表名与别名不应改大小写：%q", up)
	}
	if _, err := Format("nosuch", "x", FormatOptions{}); err == nil {
		t.Fatal("未知语言应报错")
	}
}

func TestFormatIndent(t *testing.T) {
	out, _ := Format(LangMySQL, "create table t (a int, b int)", FormatOptions{Indent: 4})
	if !strings.Contains(out, "\n    a INT,\n    b INT\n)") {
		t.Fatalf("缩进 4：%q", out)
	}
}
