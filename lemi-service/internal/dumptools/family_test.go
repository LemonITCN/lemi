package dumptools

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestFamilies(t *testing.T) {
	sha := strings.Repeat("a", 64)
	raw := `{"versions":[{"version":"8.4.13.1","tag":"tools-mysql-8.4.13.1","files":{"linux-amd64":{"name":"m.tar.gz","sha256":"` + sha + `"}}}],
	"families":{"postgres":{"versions":[
		{"version":"13.22","tag":"tools-postgres-13","files":{"linux-amd64":{"name":"p13.tar.gz","sha256":"` + sha + `"}}},
		{"version":"16.10","tag":"tools-postgres-16","files":{"linux-amd64":{"name":"p16.tar.gz","sha256":"` + sha + `"}}},
		{"version":"18.1","tag":"tools-postgres-18","files":{"darwin-arm64":{"name":"p18.tar.gz","sha256":"` + sha + `"}}}]},
	"mongo":{"versions":[{"version":"100.13.0","tag":"tools-mongo-100.13.0","files":{"linux-amd64":{"name":"mg.tar.gz","sha256":"` + sha + `"}}}]}}}`
	m, err := ParseManifest([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.VersionsOf("mysql")) != 1 || len(m.VersionsOf("postgres")) != 3 || m.VersionsOf("nope") != nil || m.FindIn("postgres", "16.10").Series != "16.10" {
		t.Fatalf("分节读取不对：%+v", m.Families)
	}
	// PostgreSQL：主版本不低于服务器的最老客户端；没有本平台的包的版本不算
	for _, c := range []struct{ server, want string }{{"12.4", "13.22"}, {"13.9", "13.22"}, {"14.2 (Debian)", "16.10"}, {"16.1", "16.10"}} {
		v, _, err := m.PickFamily("postgres", "PostgreSQL", c.server, "linux-amd64")
		if err != nil || v.Version != c.want {
			t.Errorf("服务器 %s 应选 %s，实际 %v %v", c.server, c.want, v, err)
		}
	}
	if _, _, err := m.PickFamily("postgres", "PostgreSQL", "17.0", "linux-amd64"); err == nil {
		t.Error("没有不低于 17 的客户端（18 没有本平台的包）应报错")
	}
	if v, _, err := m.PickFamily("mongo", "MongoDB", "7.0.2", "linux-amd64"); err != nil || v.Version != "100.13.0" {
		t.Errorf("Mongo 工具一份通用：%v %v", v, err)
	}
	if _, _, err := m.PickFamily("mongo", "MongoDB", "7.0.2", "windows-amd64"); err == nil {
		t.Error("没有本平台的包应报错")
	}
	// mysql 族沿用原来的规则
	if v, _, err := m.PickFamily("mysql", "MySQL", "8.4.1", "linux-amd64"); err != nil || v.Version != "8.4.13.1" {
		t.Errorf("mysql 族：%v %v", v, err)
	}
	if _, err := ParseManifest([]byte(`{"versions":[],"families":{"pg":{"versions":[{"version":"x","tag":"t"}]}}}`)); err == nil {
		t.Error("工具族里的错误版本号应被拒绝")
	}
	if _, err := ParseManifest([]byte(`{"versions":[],"families":{"../x":{"versions":[]}}}`)); err == nil {
		t.Error("工具族名不能带路径")
	}
	// 内置清单可以解析，mysql 族的版本不受影响
	b := Builtin()
	if len(b.VersionsOf("mysql")) == 0 {
		t.Fatal("内置清单的 mysql 族为空")
	}
}

func TestInstallFamily(t *testing.T) {
	platform, err := Platform()
	if err != nil {
		t.Skip(err)
	}
	pkg := makeTarGz(t, []entry{
		{name: "bin/", typ: tar.TypeDir, mode: 0o755},
		{name: "bin/" + exeName("mongodump", platform), typ: tar.TypeReg, body: "#!/bin/sh\necho dump\n", mode: 0o755},
		{name: "bin/" + exeName("mongorestore", platform), typ: tar.TypeReg, body: "#!/bin/sh\necho restore\n", mode: 0o755},
	})
	sum := sha256.Sum256(pkg)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tools-mongo-100.13.0/mg.tar.gz" {
			http.NotFound(w, r)
			return
		}
		w.Write(pkg)
	}))
	defer srv.Close()
	m := NewManager(t.TempDir(), srv.URL)
	m.Manifest = &Manifest{Families: map[string]FamilyManifest{"mongo": {Versions: []Version{{Version: "100.13.0", Series: "100.13", Tag: "tools-mongo-100.13.0",
		Files: map[string]File{platform: {Name: "mg.tar.gz", SHA256: hex.EncodeToString(sum[:])}}}}}}}
	if ok, why := m.AvailableFamily("mongo"); !ok {
		t.Fatal(why)
	}
	if ok, _ := m.AvailableFamily("postgres"); ok {
		t.Fatal("清单里没有 postgres 时不可用")
	}
	if _, _, err := m.ResolveFamily(context.Background(), "mongo", "MongoDB", "8.0.1", false, nil); err == nil {
		t.Fatal("没装且不自动安装应报错")
	}
	tool, _, err := m.ResolveFamily(context.Background(), "mongo", "MongoDB", "8.0.1", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tool.Family != "mongo" || tool.Program("mongodump") == "" || !strings.HasPrefix(tool.Dir, filepath.Join(m.Dir, "mongo-100.13.0")) {
		t.Fatalf("安装结果不对：%+v", tool)
	}
	if _, list := statusOfFamily(m, "mongo"); len(list) != 1 || !list[0].Installed {
		t.Fatalf("状态：%+v", list)
	}
	// 预装目录（布局 <族>-<版本>/<平台>/，没有完成标记也认）
	pre := t.TempDir()
	os.MkdirAll(filepath.Join(pre, "mongo-100.13.0"), 0o700)
	if err := os.Rename(tool.Dir, filepath.Join(pre, "mongo-100.13.0", platform)); err != nil {
		t.Fatal(err)
	}
	m.Preinstalled = pre
	if tl := m.InstalledFamily("mongo", &m.Manifest.Families["mongo"].Versions[0], platform); tl == nil || tl.Source != "preinstalled" {
		t.Fatalf("预装目录：%+v", tl)
	}
	if err := m.RemoveFamily("mongo", "100.13.0"); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveFamily("../x", "1.0"); err == nil {
		t.Fatal("未知工具族应拒绝")
	}
	if _, _, err := m.ResolveFamily(context.Background(), "mysql", "MySQL", "8.0", true, nil); err == nil {
		t.Fatal("mysql 族应走 Resolve")
	}
}

func statusOfFamily(m *Manager, family string) (string, []VersionStatus) {
	p, _, l := m.StatusFamily(family)
	return p, l
}
