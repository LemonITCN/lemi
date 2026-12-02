package lang

import (
	"fmt"
	"strings"
	"testing"
)

var trickyInputs = []string{
	"",
	" ",
	"\n\n",
	"'",
	"\"",
	"`",
	"/*",
	"--",
	"#",
	"$$",
	"$a$ unterminated",
	"SELECT 'unterminated",
	"SELECT \"x\\",
	"SELECT * FROM t WHERE a = 1 AND (b = 2 OR c IN (1, 2",
	"select case when a then b",
	"select ) ) ( (",
	"DELIMITER $$\nCREATE PROCEDURE p() BEGIN SELECT 1; END$$\nDELIMITER ;",
	"/*!40101 SET x=1 */;;;",
	"select 中文😀 from 表 where 列 = '值'",
	"\xff\xfe invalid utf8 \xc3",
	"db.c.find({a: [1, {b: `x${y}`}], r: /[/]/g}).sort(",
	"db.c.aggregate([{$group: {_id: '$a', n: {$sum: 1}}}, {$match: {",
	"{\"a\": [1, 2, {\"b\": \"\"\"x\"\"\"}]",
	"GET /_search\n{\"query\": {\"bool\": {\"must\": [{\"match\": {\"a\": \"b\"}}]}}\nPOST _bulk\n{}\n{}",
	"SET k \"v\\\"\nGET \\\n",
	"ZADD z 1 a \\",
	"show dbs\nuse x\nit",
	"SELECT 1;\r\nSELECT 2;\r\n",
	"\xef\xbb\xbfSELECT 1",
	"WITH x AS (SELECT 1) SELECT * FROM x",
	"insert into t values (1),(2) on duplicate key update a=values(a)",
	"create table t (a int, b varchar(10), primary key (a)) engine=innodb",
	"alter table t add column a int, drop column b",
	"select a::int[], b->>'c', $1, e'\\n' from t",
	"SELECT [a], ?1, :b, @c, $d FROM [t]",
}

// 每种语言、每个位置都调一遍所有接口：不能 panic，结果的偏移要在范围内。
func TestRobustness(t *testing.T) {
	for _, l := range Languages() {
		for i, in := range trickyInputs {
			n := u16Len(in)
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("%s 用例 %d %q panic：%v", l, i, in, r)
					}
				}()
				for _, tk := range Tokens(l, in, -1, -1) {
					if tk.Start < 0 || tk.Len <= 0 || tk.Start+tk.Len > n {
						t.Fatalf("%s 用例 %d：记号越界 %+v（长度 %d）", l, i, tk, n)
					}
				}
				for _, st := range Split(l, in) {
					if st.Start < 0 || st.End > n || st.Start > st.End {
						t.Fatalf("%s 用例 %d：语句越界 %+v", l, i, st)
					}
				}
				out, err := Format(l, in, FormatOptions{})
				if err != nil {
					t.Fatalf("%s 用例 %d：%v", l, i, err)
				}
				if l == LangMySQL || l == LangPostgres || l == LangSQLite {
					d := sqlDialectOf(l)
					strip := func(s string) string {
						var b []string
						for _, x := range sqlCode(s, d) {
							if x != ";" {
								b = append(b, x)
							}
						}
						return strings.Join(b, "\x00")
					}
					if strip(in) != strip(out) {
						t.Fatalf("%s 用例 %d：格式化改了语句\n%q\n%q", l, i, in, out)
					}
				}
				for pos := -1; pos <= n+1; pos++ {
					if s, e, ok := StatementAt(l, in, pos); ok && (s < 0 || e > n || s > e) {
						t.Fatalf("%s 用例 %d：当前语句越界 %d..%d", l, i, s, e)
					}
					sig := SignatureAt(l, in, pos)
					if sig.Params == nil || (sig.Label == "" && sig.Active != -1) || sig.Active >= len(sig.Params) {
						t.Fatalf("%s 用例 %d pos %d：参数提示不合法 %+v", l, i, pos, sig)
					}
					for _, explicit := range []bool{true, false} {
						c := Complete(l, in, pos, map[string]any{"tables": map[string]any{"t": []any{"a", "b"}}, "keys": []any{"k"}}, explicit)
						if c.From < 0 || c.To > n || c.From > c.To || c.Items == nil || len(c.Items) > MaxItems {
							t.Fatalf("%s 用例 %d pos %d：补全结果不合法 from=%d to=%d items=%d", l, i, pos, c.From, c.To, len(c.Items))
						}
					}
				}
			}()
		}
	}
}

func FuzzFormatSQL(f *testing.F) {
	for _, in := range trickyInputs {
		f.Add(in)
	}
	// 不变式：按执行时的切分规则，格式化前后语句条数相同，每条语句去掉空白、统一大写后相同
	// （随机输入里改过分隔符时同一段文字可能被认成数字或词，所以按语句文本比，不按记号种类比）
	norm := func(l, s string) []string {
		var out []string
		d := sqlDialectOf(l)
		for _, st := range Split(l, s) {
			var b strings.Builder
			for _, t := range lexSQL(st.Text, d) {
				if t.k == kLineComment || t.k == kBlockComment || t.k == kWS {
					continue
				}
				b.WriteString(st.Text[t.s:t.e])
			}
			out = append(out, strings.ToUpper(b.String()))
		}
		return out
	}
	f.Fuzz(func(t *testing.T, in string) {
		for _, l := range []string{LangMySQL, LangPostgres, LangSQLite} {
			out, _ := Format(l, in, FormatOptions{})
			a, b := fmt.Sprint(norm(l, in)), fmt.Sprint(norm(l, out))
			if a != b {
				t.Fatalf("%s 格式化改了语句：%q → %q\n%s\n%s", l, in, out, a, b)
			}
		}
	})
}

// FuzzAll：任意输入、任意位置调所有接口都不能 panic，偏移不越界。
func FuzzAll(f *testing.F) {
	for _, in := range trickyInputs {
		f.Add(in, 3)
	}
	schema := map[string]any{"tables": map[string]any{"t": []any{"a"}}, "keys": []any{"k"}, "prefixes": []any{"p:"}}
	f.Fuzz(func(t *testing.T, in string, pos int) {
		n := u16Len(in)
		if pos < 0 {
			pos = -pos
		}
		if n > 0 {
			pos %= n + 1
		}
		for _, l := range Languages() {
			Tokens(l, in, -1, -1)
			Split(l, in)
			StatementAt(l, in, pos)
			Format(l, in, FormatOptions{})
			sig := SignatureAt(l, in, pos)
			if sig.Active >= len(sig.Params) {
				t.Fatalf("%s 参数提示越界 %+v", l, sig)
			}
			c := Complete(l, in, pos, schema, true)
			if c.From < 0 || c.To > n || c.From > c.To {
				t.Fatalf("%s 补全范围越界 %d..%d（%d）", l, c.From, c.To, n)
			}
		}
	})
}

func filterSemi(a []string) []string {
	var out []string
	for _, s := range a {
		if s != ";" {
			out = append(out, s)
		}
	}
	return out
}
