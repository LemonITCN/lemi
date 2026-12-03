package postgres

// 表结构设计器的纯逻辑测试（不连数据库）：检查约束的拆分、生成与比较，索引方法的检查。
// 连真实服务器的部分在 postgres_test.go 的 TestAlterSQLConstraintRules。

import (
	"context"
	"strings"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

func TestParseCheck(t *testing.T) {
	cases := []struct {
		in   string
		want checkDef
	}{
		{"qty > 0", checkDef{expr: "qty > 0"}},
		{"  CHECK (qty > 0) NOT VALID ", checkDef{expr: "qty > 0", notValid: true}},
		{"check ((qty > 0)) no inherit not valid", checkDef{expr: "(qty > 0)", noInherit: true, notValid: true}},
		{"CHECK (a > 0) NOT ENFORCED", checkDef{expr: "a > 0", notEnforced: true}},
		{"CHECK (a > 0) ENFORCED", checkDef{expr: "a > 0"}},
		// 字符串、美元引号、注释里的括号与 NOT VALID 不算
		{"CHECK (note <> 'NOT VALID')", checkDef{expr: "note <> 'NOT VALID'"}},
		{"CHECK (a = ')') NOT VALID", checkDef{expr: "a = ')'", notValid: true}},
		{"CHECK (x <> $$)$$) NOT VALID", checkDef{expr: "x <> $$)$$", notValid: true}},
		{"CHECK (x <> E'\\')') NOT VALID", checkDef{expr: "x <> E'\\')'", notValid: true}},
		{"CHECK /* c */ (a > 0) /* NOT VALID */ -- NOT VALID", checkDef{expr: "a > 0"}},
		{"CHECK (\"we(ird\" > 0) NOT VALID", checkDef{expr: "\"we(ird\" > 0", notValid: true}},
		// check 开头的列名是表达式
		{"checked = true", checkDef{expr: "checked = true"}},
		{"check_flag IS NOT NULL", checkDef{expr: "check_flag IS NOT NULL"}},
		// 拆不开：原样使用
		{"CHECK (a > 0) NOT VALID garbage", checkDef{raw: "CHECK (a > 0) NOT VALID garbage"}},
		{"CHECK (a > 0", checkDef{raw: "CHECK (a > 0"}},
		{"CHECK a > 0", checkDef{raw: "CHECK a > 0"}},
		{"CHECK (a > 0) NOT", checkDef{raw: "CHECK (a > 0) NOT"}},
	}
	for _, c := range cases {
		if got := parseCheck(c.in); got != c.want {
			t.Errorf("%q：得到 %+v，期望 %+v", c.in, got, c.want)
		}
	}
}

func TestCheckClause(t *testing.T) {
	cases := []struct {
		ck       driver.CheckInfo
		alter    string // ALTER TABLE … ADD 里的子句
		inCreate string // CREATE TABLE 里的子句
	}{
		// 读回来的原文已带 NOT VALID、标记也是 true：只写一次
		{driver.CheckInfo{Expr: "CHECK (qty > 0) NOT VALID", NotValid: true}, "CHECK (qty > 0) NOT VALID", "CHECK (qty > 0)"},
		{driver.CheckInfo{Expr: "qty > 0", NotValid: true}, "CHECK (qty > 0) NOT VALID", "CHECK (qty > 0)"},
		{driver.CheckInfo{Expr: "CHECK (qty > 0) NOT VALID"}, "CHECK (qty > 0) NOT VALID", "CHECK (qty > 0)"},
		{driver.CheckInfo{Expr: "qty > 0"}, "CHECK (qty > 0)", "CHECK (qty > 0)"},
		{driver.CheckInfo{Expr: "CHECK (a > 0) NO INHERIT NOT VALID", NotValid: true, NoInherit: true}, "CHECK (a > 0) NO INHERIT NOT VALID", "CHECK (a > 0) NO INHERIT"},
		{driver.CheckInfo{Expr: "a > 0", NoInherit: true}, "CHECK (a > 0) NO INHERIT", "CHECK (a > 0) NO INHERIT"},
		// PostgreSQL 18 的不强制约束：convalidated 也是 false，只写 NOT ENFORCED
		{driver.CheckInfo{Expr: "CHECK (a > 0) NOT ENFORCED", NotValid: true}, "CHECK (a > 0) NOT ENFORCED", "CHECK (a > 0) NOT ENFORCED"},
		// 拆不开的原样使用，不再追加
		{driver.CheckInfo{Expr: "CHECK (a > 0) NOT VALID x", NotValid: true}, "CHECK (a > 0) NOT VALID x", "CHECK (a > 0) NOT VALID x"},
	}
	for _, c := range cases {
		d := checkOf(c.ck)
		if got := d.clause(false); got != c.alter {
			t.Errorf("%+v 修改：%q，期望 %q", c.ck, got, c.alter)
		}
		if got := d.clause(true); got != c.inCreate {
			t.Errorf("%+v 新建：%q，期望 %q", c.ck, got, c.inCreate)
		}
	}
}

func TestCompareCheck(t *testing.T) {
	nv := driver.CheckInfo{Name: "c", Expr: "CHECK (qty > 0) NOT VALID", NotValid: true} // 数据库读回来的 NOT VALID 约束
	ok := driver.CheckInfo{Name: "c", Expr: "CHECK (qty > 0)"}                           // 已校验的约束
	cases := []struct {
		name string
		o, n driver.CheckInfo
		want checkDiff
	}{
		{"原样提交", nv, nv, checkSame},
		{"只用标记", nv, driver.CheckInfo{Name: "c", Expr: "qty > 0", NotValid: true}, checkSame},
		{"只在原文里写", nv, driver.CheckInfo{Name: "c", Expr: "CHECK (qty > 0) NOT VALID"}, checkSame},
		{"去掉 NOT VALID 要校验", nv, driver.CheckInfo{Name: "c", Expr: "CHECK (qty > 0)"}, checkValidate},
		{"去掉 NOT VALID 只写表达式", nv, driver.CheckInfo{Name: "c", Expr: "qty > 0"}, checkValidate},
		{"已校验的标成 NOT VALID 当作没变", ok, nv, checkSame},
		{"关键字大小写与空白", ok, driver.CheckInfo{Name: "c", Expr: "check  (QTY > 0)"}, checkSame},
		{"表达式变了", nv, driver.CheckInfo{Name: "c", Expr: "CHECK (qty >= 0) NOT VALID", NotValid: true}, checkChanged},
		{"字符串大小写变了", driver.CheckInfo{Name: "c", Expr: "CHECK (s <> 'a'::text)"}, driver.CheckInfo{Name: "c", Expr: "CHECK (s <> 'A'::text)"}, checkChanged},
		{"字符串里的空白变了", driver.CheckInfo{Name: "c", Expr: "CHECK (s <> 'a b'::text)"}, driver.CheckInfo{Name: "c", Expr: "CHECK (s <> 'a  b'::text)"}, checkChanged},
		{"引号标识符大小写变了", driver.CheckInfo{Name: "c", Expr: `CHECK ("Qty" > 0)`}, driver.CheckInfo{Name: "c", Expr: `CHECK ("qty" > 0)`}, checkChanged},
		{"去掉 NO INHERIT", driver.CheckInfo{Name: "c", Expr: "CHECK (a > 0) NO INHERIT", NoInherit: true}, driver.CheckInfo{Name: "c", Expr: "CHECK (a > 0)"}, checkChanged},
		{"不强制的约束不谈校验", driver.CheckInfo{Name: "c", Expr: "CHECK (a > 0) NOT ENFORCED", NotValid: true}, driver.CheckInfo{Name: "c", Expr: "CHECK (a > 0) NOT ENFORCED"}, checkSame},
		{"改成强制", driver.CheckInfo{Name: "c", Expr: "CHECK (a > 0) NOT ENFORCED", NotValid: true}, driver.CheckInfo{Name: "c", Expr: "CHECK (a > 0)"}, checkChanged},
	}
	for _, c := range cases {
		if got := compareCheck(c.o, c.n); got != c.want {
			t.Errorf("%s：得到 %d，期望 %d", c.name, got, c.want)
		}
	}
}

func TestIndexMethod(t *testing.T) {
	ok := []struct {
		ix   driver.IndexInfo
		want string
	}{
		{driver.IndexInfo{Name: "a", Unique: true}, ""},
		{driver.IndexInfo{Name: "a", Unique: true, Type: "BTREE"}, ""},
		{driver.IndexInfo{Name: "a", Unique: true, Primary: true, Type: "btree"}, ""},
		{driver.IndexInfo{Name: "a", Type: "HASH"}, "hash"},
		{driver.IndexInfo{Name: "a", Type: "gin"}, "gin"},
		{driver.IndexInfo{Name: "a", Type: "SPATIAL"}, "gist"},
		{driver.IndexInfo{Name: "a", Type: "bloom"}, "bloom"},
	}
	for _, c := range ok {
		if got, err := indexMethod(&c.ix); err != nil || got != c.want {
			t.Errorf("%+v：%q %v，期望 %q", c.ix, got, err, c.want)
		}
	}
	bad := []struct {
		ix   driver.IndexInfo
		want []string
	}{
		{driver.IndexInfo{Name: "u_hash", Unique: true, Type: "HASH"}, []string{"唯一索引 u_hash", "HASH", "只有 B-tree", "取消「唯一」"}},
		{driver.IndexInfo{Name: "u_gin", Unique: true, Type: "gin"}, []string{"唯一索引 u_gin", "GIN"}},
		{driver.IndexInfo{Name: "u", Unique: true, Type: "GIST"}, []string{"GIST"}},
		{driver.IndexInfo{Name: "u", Unique: true, Type: "BRIN"}, []string{"BRIN"}},
		{driver.IndexInfo{Name: "u", Unique: true, Type: "SPGIST"}, []string{"SPGIST"}},
		{driver.IndexInfo{Name: "u", Unique: true, Type: "SPATIAL"}, []string{"SPATIAL"}},
		{driver.IndexInfo{Name: "u", Unique: true, Type: "bloom"}, []string{"BLOOM"}},
		{driver.IndexInfo{Columns: []string{"a", "b"}, Unique: true, Type: "HASH"}, []string{"唯一索引 （a, b）"}},
		{driver.IndexInfo{Name: "PRIMARY", Primary: true, Unique: true, Type: "HASH"}, []string{"主键 PRIMARY", "只能是 B-tree"}},
		{driver.IndexInfo{Name: "f", Type: "FULLTEXT"}, []string{"FULLTEXT", "to_tsvector"}},
		{driver.IndexInfo{Name: "x", Type: "btree (a); DROP TABLE t; --"}, []string{"方法不正确"}},
	}
	for _, c := range bad {
		_, err := indexMethod(&c.ix)
		if err == nil {
			t.Errorf("%+v 应被拒绝", c.ix)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%+v：%q 里没有 %q", c.ix, err, w)
			}
		}
	}
}

// AlterSQL 生成预览就拒绝唯一索引配非 btree 方法（新建表的路径；修改已有表的路径在 TestAlterSQLConstraintRules 里连服务器测）。
func TestAlterSQLRejectsUniqueNonBtree(t *testing.T) {
	c := &Conn{}
	cols := []driver.ColumnDesign{{Name: "id", Type: "integer", PrimaryKey: true}, {Name: "v", Type: "text", Nullable: true}}
	for _, m := range []string{"HASH", "GIN", "GIST", "BRIN", "SPGIST"} {
		d := &driver.TableDesign{Name: "t", Columns: cols, Indexes: []driver.IndexInfo{{Name: "t_v", Columns: []string{"v"}, Unique: true, Type: m}}}
		if st, err := c.AlterSQL(context.Background(), "public", nil, d); err == nil || !strings.Contains(err.Error(), "B-tree") {
			t.Errorf("%s：%v %v", m, st, err)
		}
	}
	// 非唯一的 hash 索引、唯一的 btree 索引照常生成；CREATE TABLE 里的检查约束不写 NOT VALID
	d := &driver.TableDesign{Name: "t", Columns: cols, Indexes: []driver.IndexInfo{
		{Name: "t_v_h", Columns: []string{"v"}, Type: "HASH"}, {Name: "t_v_u", Columns: []string{"v"}, Unique: true, Type: "BTREE"}},
		Checks: []driver.CheckInfo{{Name: "v_len", Expr: "CHECK (length(v) > 0) NOT VALID", NotValid: true}}}
	st, err := c.AlterSQL(context.Background(), "public", nil, d)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(st, ";\n")
	for _, w := range []string{`CREATE INDEX "t_v_h" ON "public"."t" USING hash ("v")`, `CREATE UNIQUE INDEX "t_v_u" ON "public"."t" ("v")`, `CONSTRAINT "v_len" CHECK (length(v) > 0)`} {
		if !strings.Contains(all, w) {
			t.Errorf("没有 %s：\n%s", w, all)
		}
	}
	if strings.Contains(all, "NOT VALID") {
		t.Errorf("CREATE TABLE 里不应写 NOT VALID：\n%s", all)
	}
}
