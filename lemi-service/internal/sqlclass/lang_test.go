package sqlclass

import (
	"reflect"
	"strings"
	"testing"
)

func TestClassifyLangDispatch(t *testing.T) {
	for _, s := range []string{"SELECT * FROM a.b", "DELETE FROM t", "WITH x AS (SELECT 1) SELECT * FROM x", "USE app"} {
		if got, want := ClassifyLang("sql:mysql", s), Classify(s, "mysql"); !reflect.DeepEqual(got, want) {
			t.Fatalf("sql:mysql 应与 Classify 一致：%+v %+v", got, want)
		}
		if got, want := ClassifyLang("sql:sqlite", s), Classify(s, "sqlite"); !reflect.DeepEqual(got, want) {
			t.Fatalf("sql:sqlite 应与 Classify 一致：%+v %+v", got, want)
		}
	}
	if got := CTENamesLang("sql:mysql", "WITH x AS (SELECT 1) SELECT * FROM x"); !reflect.DeepEqual(got, []string{"x"}) {
		t.Fatalf("CTE 名不对：%v", got)
	}
	// 没注册的 SQL 方言交给 Classify
	if got := ClassifyLang("sql:postgres", "SELECT 1"); got.Kind != Read || !got.ReturnsRows {
		t.Fatalf("没注册的 SQL 方言应走 Classify：%+v", got)
	}
	// 未知语言：按写处理、表引用不完整（只读会话与白名单都拒绝）
	u := ClassifyLang("unknown", "  flushall now")
	if u.Kind != Other || u.TablesComplete || u.ReadOnlyOK() || !u.IsWrite() || u.Keyword != "FLUSHALL" {
		t.Fatalf("未知语言的分类不对：%+v", u)
	}
	// 注册后按语言分派
	RegisterLanguage("test-kv", Language{Classify: func(s string) Info {
		f := strings.Fields(strings.ToUpper(s))
		switch f[0] {
		case "GET":
			return Info{Kind: Read, Keyword: "GET", ReturnsRows: true, TablesComplete: true, Tables: []TableRef{{Table: strings.Fields(s)[1]}}}
		case "FLUSHALL":
			return Info{Kind: Admin, Keyword: "FLUSHALL", TablesComplete: true, Dangerous: "清空", Confirm: "清空全部数据"}
		}
		return Info{Kind: DML, Keyword: f[0], TablesComplete: true}
	}})
	if !Registered("test-kv") {
		t.Fatal("应已注册")
	}
	g := ClassifyLang("test-kv", "GET session:1")
	if !g.ReadOnlyOK() || g.Tables[0].Table != "session:1" {
		t.Fatalf("注册的分类器没有生效：%+v", g)
	}
	if f := ClassifyLang("test-kv", "FLUSHALL"); f.Confirm == "" || !f.IsWrite() {
		t.Fatalf("Confirm 应带出来：%+v", f)
	}
	if CTENamesLang("test-kv", "GET a") != nil {
		t.Fatal("没有 CTENames 时应为空")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("没有分类函数应 panic")
		}
	}()
	RegisterLanguage("bad", Language{})
}
