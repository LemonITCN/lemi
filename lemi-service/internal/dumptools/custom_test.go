package dumptools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeProgram 写一个打印 out 的脚本，返回绝对路径。
func fakeProgram(t *testing.T, dir, name, out string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho '"+out+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFamiliesOrder(t *testing.T) {
	var ids []string
	for _, f := range Families() {
		ids = append(ids, f.ID)
	}
	if len(ids) < 3 || strings.Join(ids[:3], ",") != "mysql,postgres,mongo" {
		t.Fatalf("工具族顺序不对：%v", ids)
	}
}

func TestCustomFamilyTool(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("用 shell 脚本模拟客户端")
	}
	ctx := context.Background()
	dir := t.TempDir()
	dump := fakeProgram(t, dir, "mongodump", "mongodump version: 100.10.0\ngit version: abc\nGo version: go1.22")
	restore := fakeProgram(t, dir, "mongorestore", "mongorestore version: 100.10.0")
	tool, err := CustomFamilyTool(ctx, "mongo", map[string]string{"mongodump": dump, "mongorestore": " " + restore + " "})
	if err != nil {
		t.Fatal(err)
	}
	if tool.Version != "100.10.0" || tool.Source != "custom" || tool.Program("mongorestore") != restore || tool.Family != "mongo" {
		t.Fatalf("自定义客户端不对：%+v", tool)
	}
	if tool, err := CustomFamilyTool(ctx, "mongo", map[string]string{"mongodump": "", "mongorestore": " "}); tool != nil || err != nil {
		t.Fatalf("全部为空表示没有指定：%v %v", tool, err)
	}
	for _, c := range []struct {
		name string
		in   map[string]string
		want string
	}{
		{"缺一个程序", map[string]string{"mongodump": dump}, "请同时指定"},
		{"不认识的程序", map[string]string{"mongodump": dump, "mongorestore": restore, "bsondump": dump}, "不是"},
		{"程序装反了", map[string]string{"mongodump": restore, "mongorestore": restore}, "不是 mongodump"},
		{"相对路径", map[string]string{"mongodump": "bin/mongodump", "mongorestore": restore}, "绝对路径"},
		{"不存在", map[string]string{"mongodump": filepath.Join(dir, "nope"), "mongorestore": restore}, "不存在"},
		{"不是这一族的程序", map[string]string{"mongodump": fakeProgram(t, dir, "x", "hello 1.2.3"), "mongorestore": restore}, "MongoDB Database Tools"},
	} {
		if _, err := CustomFamilyTool(ctx, "mongo", c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：应报「%s」，实际 %v", c.name, c.want, err)
		}
	}
	// postgres：输出里要有 (PostgreSQL)
	pg := map[string]string{
		"pg_dump":    fakeProgram(t, dir, "pg_dump", "pg_dump (PostgreSQL) 16.4"),
		"pg_restore": fakeProgram(t, dir, "pg_restore", "pg_restore (PostgreSQL) 16.4"),
		"psql":       fakeProgram(t, dir, "psql", "psql (PostgreSQL) 16.4 (Homebrew)"),
	}
	if tool, err := CustomFamilyTool(ctx, "postgres", pg); err != nil || tool.Version != "16.4" {
		t.Fatalf("PostgreSQL 自定义客户端：%+v %v", tool, err)
	}
	pg["psql"] = fakeProgram(t, dir, "psql-other", "psql 1.0")
	if _, err := CustomFamilyTool(ctx, "postgres", pg); err == nil || !strings.Contains(err.Error(), "psql") {
		t.Fatalf("不是 PostgreSQL 的 psql 应报错：%v", err)
	}
	if _, err := CustomFamilyTool(ctx, "mysql", nil); err == nil {
		t.Fatal("mysql 族应走 CustomTool")
	}
	if _, err := CustomFamilyTool(ctx, "nope", nil); err == nil {
		t.Fatal("未知工具族应报错")
	}
}

// 管理员指定了程序：ResolveFamily 直接用它（不按清单选、不下载），AvailableFamily 为可用。
func TestResolveFamilyCustom(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("用 shell 脚本模拟客户端")
	}
	ctx := context.Background()
	dir := t.TempDir()
	m := NewManager(t.TempDir(), "http://127.0.0.1:1")
	m.Manifest = &Manifest{} // 清单里一个包也没有
	if ok, why := m.AvailableFamily("mongo"); ok || !strings.Contains(why, "指定服务器上已安装的") {
		t.Fatalf("清单为空且没有指定程序时应不可用：%v %s", ok, why)
	}
	custom := map[string]map[string]string{}
	m.FamilyCustom = func(family string) map[string]string { return custom[family] }
	if m.HasCustom("mongo") {
		t.Fatal("还没有指定")
	}
	custom["mongo"] = map[string]string{
		"mongodump":    fakeProgram(t, dir, "mongodump", "mongodump version: 100.9.4"),
		"mongorestore": fakeProgram(t, dir, "mongorestore", "mongorestore version: 100.9.4"),
	}
	if ok, why := m.AvailableFamily("mongo"); !ok || !m.HasCustom("mongo") {
		t.Fatalf("指定了程序应可用：%s", why)
	}
	tool, warns, err := m.ResolveFamily(ctx, "mongo", "MongoDB", "8.0.1", false, nil)
	if err != nil || tool.Source != "custom" || tool.Version != "100.9.4" || len(warns) != 0 {
		t.Fatalf("应直接用指定的程序：%+v %v %v", tool, warns, err)
	}
	// 指定的程序坏了：报错，不偷偷改用清单
	custom["mongo"]["mongorestore"] = filepath.Join(dir, "gone")
	if _, _, err := m.ResolveFamily(ctx, "mongo", "MongoDB", "8.0.1", true, nil); err == nil || !strings.Contains(err.Error(), "系统设置里指定的客户端不可用") {
		t.Fatalf("指定的程序不可用时应报错：%v", err)
	}
	// 其他族不受影响；mysql 族不看 FamilyCustom
	if m.HasCustom("postgres") || m.HasCustom("mysql") {
		t.Fatal("只有 mongo 指定了程序")
	}
}
