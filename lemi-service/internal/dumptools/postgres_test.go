package dumptools

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const testPGManifest = `{"postgres": {"versions": [
 {"version": "13.22", "tag": "tools-postgres-13", "files": {"linux-amd64": {"name": "postgres-client-13.22-linux-amd64.tar.gz", "sha256": "` + sha64 + `"}}},
 {"version": "16.10", "series": "16", "tag": "tools-postgres-16", "files": {"linux-amd64": {"name": "postgres-client-16.10-linux-amd64.tar.gz", "sha256": "` + sha64 + `"},
   "darwin-arm64": {"name": "postgres-client-16.10-darwin-arm64.tar.gz", "sha256": "` + sha64 + `"}}},
 {"version": "16.9", "tag": "tools-postgres-16", "files": {"linux-amd64": {"name": "postgres-client-16.9-linux-amd64.tar.gz", "sha256": "` + sha64 + `"}}},
 {"version": "18.1", "tag": "tools-postgres-18", "files": {"linux-amd64": {"name": "postgres-client-18.1-linux-amd64.tar.gz", "sha256": "` + sha64 + `"}}}
]}}`

const sha64 = "0000000000000000000000000000000000000000000000000000000000000000"

func TestPGManifestAndPick(t *testing.T) {
	if _, err := ParsePGManifest(pgManifestJSON); err != nil {
		t.Fatalf("内置清单：%v", err)
	}
	m, err := ParsePGManifest([]byte(testPGManifest))
	if err != nil {
		t.Fatal(err)
	}
	if m.Versions[0].Series != "13" {
		t.Fatalf("主版本应从版本号推出：%+v", m.Versions[0])
	}
	cases := []struct {
		major    int
		platform string
		want     string
		warn     bool
		err      bool
	}{
		{9, "linux-amd64", "13.22", true, false},
		{12, "linux-amd64", "13.22", false, false},
		{13, "linux-amd64", "13.22", false, false},
		{14, "linux-amd64", "16.10", true, false},  // 没有 14：用不低于它的最老版本
		{16, "linux-amd64", "16.10", false, false}, // 同主版本取最新
		{18, "linux-amd64", "18.1", false, false},
		{19, "linux-amd64", "", false, true}, // 比清单新
		{13, "darwin-arm64", "16.10", true, false},
		{17, "darwin-arm64", "", false, true},
		{16, "windows-amd64", "", false, true},
	}
	for _, c := range cases {
		v, warns, err := m.PickPG(c.major, c.platform)
		if (err != nil) != c.err {
			t.Errorf("%d/%s：错误 %v", c.major, c.platform, err)
			continue
		}
		if err == nil && v.Version != c.want {
			t.Errorf("%d/%s：选了 %s，应为 %s", c.major, c.platform, v.Version, c.want)
		}
		if (len(warns) > 0) != c.warn {
			t.Errorf("%d/%s：警告 %v", c.major, c.platform, warns)
		}
	}
	if PGServerMajor(160004) != 16 || PGServerMajor(90624) != 9 || PGServerMajor(130022) != 13 {
		t.Fatal("PGServerMajor")
	}
	bad := strings.Replace(testPGManifest, `"tag": "tools-postgres-13"`, `"tag": "../x"`, 1)
	if _, err := ParsePGManifest([]byte(bad)); err == nil {
		t.Fatal("标签里有路径分隔符应报错")
	}
}

func TestParsePGVersion(t *testing.T) {
	for in, want := range map[string]string{"pg_dump (PostgreSQL) 17.2\n": "17.2", "psql (PostgreSQL) 16.10 (Debian 16.10-1.pgdg120+1)": "16.10",
		"pg_restore (PostgreSQL) 18beta1": "18"} {
		v, _, err := parsePGVersion(in)
		if err != nil || v != want {
			t.Errorf("%q：%q %v", in, v, err)
		}
	}
	if _, _, err := parsePGVersion("mysqldump  Ver 8.0.36"); err == nil {
		t.Fatal("不是 PostgreSQL 客户端应报错")
	}
}

func TestPGQuoting(t *testing.T) {
	if got := connValue(`a'b\c d`); got != `'a\'b\\c d'` {
		t.Fatal(got)
	}
	if got := pgpassEscape(`p:a\ss`); got != `p\:a\\ss` {
		t.Fatal(got)
	}
	args, err := PGDumpArgs("host='h'", PGDumpOptions{Format: "custom", Schemas: []string{`App"x`, "public"}})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--format=custom", "--compress=0", `--schema="App""x"`, `--schema="public"`, "--no-owner", "--no-password", "--dbname=host='h'"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("缺少 %s：%s", want, joined)
		}
	}
	if _, err := PGDumpArgs("x", PGDumpOptions{Format: "tar"}); err == nil {
		t.Fatal("未知格式应报错")
	}
}

func TestPreparePG(t *testing.T) {
	t.Setenv("PGPASSWORD", "leak")
	t.Setenv("PGHOST", "evil")
	tool := &PGTool{Major: 13}
	root := t.TempDir()
	s, err := tool.preparePG(context.Background(), PGConn{Host: "db.example", Port: 5433, User: "u'1", Password: "p:w\\d", Database: "app",
		SSLMode: "verify-ca", SSLCA: "CA-PEM", SSLCert: "CERT", SSLKey: "KEY"}, root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	for _, want := range []string{"host='db.example'", "port=5433", "dbname='app'", `user='u\'1'`, "sslmode=verify-ca", "sslrootcert=", "sslcert=", "sslkey="} {
		if !strings.Contains(s.conninfo, want) {
			t.Fatalf("连接串缺少 %s：%s", want, s.conninfo)
		}
	}
	if strings.Contains(s.conninfo, "p:w") {
		t.Fatal("口令不能出现在连接串里")
	}
	b, err := os.ReadFile(filepath.Join(s.dir, "pgpass"))
	if err != nil || string(b) != "*:*:*:*:p\\:w\\\\d\n" {
		t.Fatalf("pgpass：%q %v", b, err)
	}
	if runtime.GOOS != "windows" {
		for _, f := range []string{"pgpass", "root.crt", "client.crt", "client.key"} {
			fi, err := os.Stat(filepath.Join(s.dir, f))
			if err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("%s 的权限应为 0600：%v %v", f, fi, err)
			}
		}
	}
	var env bytes.Buffer
	for _, e := range s.env {
		env.WriteString(e + "\n")
	}
	if strings.Contains(env.String(), "PGPASSWORD=") || strings.Contains(env.String(), "PGHOST=") || !strings.Contains(env.String(), "PGPASSFILE=") {
		t.Fatalf("环境变量没清理干净：%s", env.String())
	}
	dir := s.dir
	s.close()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("临时目录没删掉")
	}
	// 老客户端 + verify-full 没有 CA：报错
	if _, err := tool.preparePG(context.Background(), PGConn{Host: "h", SSLMode: "verify-full"}, root); err == nil {
		t.Fatal("13 的客户端没有 CA 时应报错")
	}
	// 16+ 用系统根证书
	s2, err := (&PGTool{Major: 16}).preparePG(context.Background(), PGConn{Host: "h", SSLMode: "verify-full"}, root)
	if err != nil || !strings.Contains(s2.conninfo, "sslrootcert=system") {
		t.Fatalf("%v %s", err, s2.conninfo)
	}
	s2.close()
}

// LEMI_TEST_PG_BIN=<含 pg_dump、psql 的目录> LEMI_TEST_PG_DSN_HOST=127.0.0.1:5432 LEMI_TEST_PG_PASSWORD=… 时，真实运行一次 pg_dump 与 psql。
func TestPGToolRealRun(t *testing.T) {
	bin := os.Getenv("LEMI_TEST_PG_BIN")
	addr := os.Getenv("LEMI_TEST_PG_ADDR")
	if bin == "" || addr == "" {
		t.Skip("没有设置 LEMI_TEST_PG_BIN / LEMI_TEST_PG_ADDR")
	}
	host, port, _ := strings.Cut(addr, ":")
	p := 5432
	if port != "" {
		p = atoiOr(port, 5432)
	}
	_, major, err := DetectPGVersion(context.Background(), filepath.Join(bin, "pg_dump"))
	if err != nil {
		t.Fatal(err)
	}
	tool := &PGTool{Major: major, PgDump: filepath.Join(bin, "pg_dump"), PgRestore: filepath.Join(bin, "pg_restore"), Psql: filepath.Join(bin, "psql")}
	c := PGConn{Host: host, Port: p, User: envOr("LEMI_TEST_PG_USER", "postgres"), Password: os.Getenv("LEMI_TEST_PG_PASSWORD"), Database: "postgres", SSLMode: "disable"}
	var out bytes.Buffer
	if _, err := tool.Dump(context.Background(), c, PGDumpOptions{Schemas: []string{"public"}}, t.TempDir(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "PostgreSQL database dump") {
		t.Fatalf("pg_dump 输出不对：%.200s", out.String())
	}
	if _, err := tool.Restore(context.Background(), c, "plain", t.TempDir(), strings.NewReader("SELECT 1;\n")); err != nil {
		t.Fatal(err)
	}
	c.Password = "wrong"
	if _, err := tool.Restore(context.Background(), c, "plain", t.TempDir(), strings.NewReader("SELECT 1;\n")); err == nil {
		t.Fatal("口令错误应失败")
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func atoiOr(s string, def int) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return def
		}
		n = n*10 + int(r-'0')
	}
	return n
}
