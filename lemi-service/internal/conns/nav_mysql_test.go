package conns

import (
	"context"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// MySQL 的对象树适配器：根层是库（系统库带 system），库下是分组文件夹（带 children 与数量），
// 连接设置了默认库时只显示这个库（与旧对象树一致）。
// LEMI_TEST_MYSQL_ADDR=127.0.0.1:3306 LEMI_TEST_MYSQL_PASSWORD=... go test ./internal/conns -run MySQLNav
func TestMySQLNav(t *testing.T) {
	f := setup(t)
	c := mysqlConn(t, f)
	ctx := context.Background()
	lvl := f.s.Access(ctx, f.owner, c)
	cs, err := f.s.OpenConsole(ctx, f.owner, c, lvl, "", "ui", false, 30)
	if err != nil {
		t.Fatal(err)
	}
	res := f.s.Exec(ctx, cs, "DROP DATABASE IF EXISTS lemi_nav_test; CREATE DATABASE lemi_nav_test; USE lemi_nav_test;"+
		"CREATE TABLE t (id INT PRIMARY KEY) COMMENT '测试表'; CREATE VIEW v AS SELECT id FROM t;"+
		"CREATE PROCEDURE p() SELECT 1", ExecOptions{StopOnError: true})
	for _, r := range res {
		if r.Kind == "error" {
			t.Fatalf("%s：%s", r.Statement, r.Error)
		}
	}
	f.s.CloseConsole(cs.ID)
	t.Cleanup(func() {
		cs, err := f.s.OpenConsole(ctx, f.owner, c, lvl, "", "ui", false, 30)
		if err == nil {
			f.s.Exec(ctx, cs, "DROP DATABASE IF EXISTS lemi_nav_test", ExecOptions{})
			f.s.CloseConsole(cs.ID)
		}
	})
	root, err := f.s.Navigate(ctx, c, driver.NavRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var app, sys *driver.NavNode
	for i := range root.Nodes {
		switch root.Nodes[i].Name {
		case "lemi_nav_test":
			app = &root.Nodes[i]
		case "mysql":
			sys = &root.Nodes[i]
		}
	}
	if app == nil || sys == nil || !sys.System || app.System || app.Kind != driver.NavDatabase {
		t.Fatalf("根层应有测试库与系统库：%+v", root.Nodes)
	}
	lv, err := f.s.Navigate(ctx, c, driver.NavRequest{Path: app.Path})
	if err != nil {
		t.Fatal(err)
	}
	var groups []string
	for _, n := range lv.Nodes {
		groups = append(groups, n.Group)
		if n.Count != len(n.Children) {
			t.Fatalf("分组数量与 children 不一致：%+v", n)
		}
	}
	if len(groups) != 3 || groups[0] != "tables" || groups[1] != "views" || groups[2] != "procedures" {
		t.Fatalf("分组不对：%v", groups)
	}
	if tb := lv.Nodes[0].Children[0]; tb.Name != "t" || tb.Comment != "测试表" || tb.Open != driver.ActData {
		t.Fatalf("表节点不对：%+v", tb)
	}
	// 设置了默认库：根层只显示它
	in := &Input{Name: c.Name, Driver: "mysql", Params: map[string]any{"database": "lemi_nav_test"}}
	p, _ := f.s.DecryptParams(c)
	for _, k := range []string{"host", "port", "user", "password", "tls_mode"} {
		in.Params[k] = p[k]
	}
	if err := f.s.Update(ctx, c, in); err != nil {
		t.Fatal(err)
	}
	root, err = f.s.Navigate(ctx, c, driver.NavRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(root.Nodes) != 1 || root.Nodes[0].Name != "lemi_nav_test" {
		t.Fatalf("设置默认库后根层应只有它：%+v", root.Nodes)
	}
}
