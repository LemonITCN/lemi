package conns

import (
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

func TestAllowPatterns(t *testing.T) {
	type c struct {
		cat, db, obj string
		want         bool
	}
	check := func(name string, a Allow, cases []c) {
		t.Helper()
		for _, x := range cases {
			if got := a.Table(x.cat, x.db, x.obj); got != x.want {
				t.Errorf("%s：%q.%q.%q 应为 %v", name, x.cat, x.db, x.obj, x.want)
			}
		}
	}
	// 关系库（没有 catalog 层）：与原来的 AllowsTable 一致
	my := Allow{Patterns: []string{"app.order*", "crm"}, Model: driver.ModelRelational}
	check("mysql", my, []c{{"", "app", "orders", true}, {"", "APP", "Orders_2", true}, {"", "app", "users", false}, {"", "crm", "x", true}, {"", "other", "t", false}})
	if !my.Database("", "crm") || my.Database("", "other") {
		t.Error("mysql 库判断不对")
	}

	// PostgreSQL：数据库.模式.表；模式.表 = 默认数据库；只写模式 = 默认数据库里的整个模式
	pg := Allow{Patterns: []string{"sales.public.orders", "public.users", "audit", "*.reporting.*"}, Model: driver.ModelRelational, HasCatalogs: true, DefaultCatalog: "postgres"}
	check("pg", pg, []c{
		{"sales", "public", "orders", true},
		{"sales", "public", "users", false},   // public.users 只指默认数据库
		{"", "public", "users", true},         // 空 catalog = 默认数据库
		{"postgres", "public", "users", true}, // 写出默认库名也一样
		{"", "audit", "log", true},
		{"sales", "audit", "log", false},
		{"any", "reporting", "x", true},
		{"", "public", "orders", false},
	})
	if !pg.Catalog("sales") || !pg.Catalog("other") || !pg.Database("", "audit") || pg.Database("sales", "audit") {
		t.Error("pg 的库 / catalog 判断不对")
	}
	pg2 := Allow{Patterns: []string{"sales.public.orders", "public.users"}, Model: driver.ModelRelational, HasCatalogs: true, DefaultCatalog: "postgres"}
	if !pg2.Catalog("sales") || !pg2.Catalog("") || pg2.Catalog("other") {
		t.Error("pg 的 catalog 判断不对")
	}

	// MongoDB：数据库.集合（集合名可以带点）
	mg := Allow{Patterns: []string{"app.users", "app.fs.*", "logs"}, Model: driver.ModelDocument}
	check("mongo", mg, []c{{"", "app", "users", true}, {"", "app", "fs.files", true}, {"", "app", "orders", false}, {"", "logs", "events.2026", true}})

	// Redis：库号.键模式（区分大小写，* 可以跨越 / 与 .）
	rd := Allow{Patterns: []string{"0.session:*", "1.cache:[a-c]?", "2"}, Model: driver.ModelKeyValue}
	check("redis", rd, []c{
		{"", "0", "session:abc/def.x", true},
		{"", "0", "Session:1", false},
		{"", "0", "user:1", false},
		{"", "1", "cache:b1", true},
		{"", "1", "cache:d1", false},
		{"", "2", "anything", true},
		{"", "3", "session:1", false},
	})
	if !rd.Database("", "0") || rd.Database("", "5") {
		t.Error("redis 库判断不对")
	}

	// Elasticsearch：_.索引模式，也可以直接写索引模式（索引名可以带点）
	es := Allow{Patterns: []string{"_.logs-*", "metrics-2026.*", ".kibana"}, Model: driver.ModelSearch}
	check("es", es, []c{
		{"", "_", "logs-app", true},
		{"", "_", "metrics-2026.01.01", true},
		{"", "", "metrics-2026.01.01", true},
		{"", "_", ".kibana", true},
		{"", "_", "secrets", false},
	})
	if !es.Database("", "_") {
		t.Error("es 的 _ 库应可见")
	}
	all := Allow{Patterns: []string{"_"}, Model: driver.ModelSearch}
	if !all.Table("", "_", "x") {
		t.Error("es 只写 _ 应允许全部索引")
	}
	if !(Allow{}).Table("", "a", "b") || !(Allow{}).Empty() {
		t.Error("空白名单不限")
	}
}

func TestGlobMatch(t *testing.T) {
	for _, x := range []struct {
		p, s string
		ok   bool
	}{
		{"*", "", true}, {"a*b", "a/x.y/b", true}, {"a?c", "abc", true}, {"a?c", "ac", false},
		{"[a-c]x", "bx", true}, {"[^a-c]x", "bx", false}, {"[!a]x", "zx", true}, {`a\*`, "a*", true}, {`a\*`, "ab", false},
		{"[ab", "[ab", true}, {"*.log", "x.log", true}, {"*.log", "x.logs", false}, {"中*", "中文", true},
	} {
		if got := GlobMatch(x.p, x.s); got != x.ok {
			t.Errorf("GlobMatch(%q, %q) = %v，应为 %v", x.p, x.s, got, x.ok)
		}
	}
}
