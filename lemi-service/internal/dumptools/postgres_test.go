package dumptools

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testPGManifest = `{"versions": [], "families": {"postgres": {"versions": [
 {"version": "13.22", "tag": "tools-postgres-13", "files": {"linux-amd64": {"name": "postgres-client-13.22-linux-amd64.tar.gz", "sha256": "` + sha64 + `"}}},
 {"version": "16.10", "series": "16", "tag": "tools-postgres-16", "files": {"linux-amd64": {"name": "postgres-client-16.10-linux-amd64.tar.gz", "sha256": "` + sha64 + `"},
   "darwin-arm64": {"name": "postgres-client-16.10-darwin-arm64.tar.gz", "sha256": "` + sha64 + `"}}},
 {"version": "16.9", "tag": "tools-postgres-16", "files": {"linux-amd64": {"name": "postgres-client-16.9-linux-amd64.tar.gz", "sha256": "` + sha64 + `"}}},
 {"version": "18.1", "tag": "tools-postgres-18", "files": {"linux-amd64": {"name": "postgres-client-18.1-linux-amd64.tar.gz", "sha256": "` + sha64 + `"}}}
]}}}`

const sha64 = "0000000000000000000000000000000000000000000000000000000000000000"

func TestPGManifestAndPick(t *testing.T) {
	if f, ok := FamilyByID("postgres"); !ok || f.Verify == nil || strings.Join(f.Programs, ",") != "pg_dump,pg_restore,psql" {
		t.Fatalf("postgres 工具族：%+v", f)
	}
	if b := Builtin(); b.Families == nil {
		t.Fatal("内置清单应有 families.postgres")
	}
	m, err := ParseManifest([]byte(testPGManifest))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		server   string
		platform string
		want     string
		warn     bool
		err      bool
	}{
		{"9.6.24", "linux-amd64", "13.22", true, false},
		{"12.20", "linux-amd64", "13.22", false, false},
		{"13.5", "linux-amd64", "13.22", false, false},
		{"140005", "linux-amd64", "16.10", true, false}, // 没有 14：用不低于它的最老版本；也接受 server_version_num
		{"16.4", "linux-amd64", "16.10", false, false},  // 同主版本取最新（16.10 比 16.9 新）
		{"18.1", "linux-amd64", "18.1", false, false},
		{"19.0", "linux-amd64", "", false, true}, // 比清单新
		{"13.1", "darwin-arm64", "16.10", true, false},
		{"17.2", "darwin-arm64", "", false, true},
		{"16.4", "windows-amd64", "", false, true},
		{"x", "linux-amd64", "", false, true},
	}
	for _, c := range cases {
		v, warns, err := m.PickFamily("postgres", "PostgreSQL", c.server, c.platform)
		if (err != nil) != c.err {
			t.Errorf("%s/%s：错误 %v", c.server, c.platform, err)
			continue
		}
		if err == nil && v.Version != c.want {
			t.Errorf("%s/%s：选了 %s，应为 %s", c.server, c.platform, v.Version, c.want)
		}
		if (len(warns) > 0) != c.warn {
			t.Errorf("%s/%s：警告 %v", c.server, c.platform, warns)
		}
	}
	if PGServerMajor(160004) != 16 || PGServerMajor(90624) != 9 || PGServerMajor(130022) != 13 {
		t.Fatal("PGServerMajor")
	}
	bad := strings.Replace(testPGManifest, `"tag": "tools-postgres-13"`, `"tag": "../x"`, 1)
	if _, err := ParseManifest([]byte(bad)); err == nil {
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
	// 经本机转发：hostaddr 是转发地址，host 仍是真实主机名，verify-full 不降级
	fwd, err := tool.preparePG(context.Background(), PGConn{Host: "db.example", Port: 5432, SSLMode: "verify-full", SSLCA: "CA",
		Dial: (&net.Dialer{}).DialContext}, root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fwd.conninfo, "host='db.example'") || !strings.Contains(fwd.conninfo, "hostaddr='127.0.0.1'") ||
		!strings.Contains(fwd.conninfo, "sslmode=verify-full") || len(fwd.warnings) != 0 {
		t.Fatalf("经转发的连接串：%s %v", fwd.conninfo, fwd.warnings)
	}
	fwd.close()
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

// LEMI_TEST_PG_BIN=<含 pg_dump、pg_restore、psql 的目录> LEMI_TEST_PG_ADDR=127.0.0.1:5432 LEMI_TEST_PG_PASSWORD=… 时，
// 用这套客户端真实跑一遍 psql 还原、pg_dump（plain / custom、直连 / 经本机转发）、pg_restore。
func TestPGToolRealRun(t *testing.T) {
	bin := os.Getenv("LEMI_TEST_PG_BIN")
	if bin == "" || os.Getenv("LEMI_TEST_PG_ADDR") == "" {
		t.Skip("没有设置 LEMI_TEST_PG_BIN / LEMI_TEST_PG_ADDR")
	}
	exe := func(n string) string { return filepath.Join(bin, exeName(n, runtime.GOOS+"-"+runtime.GOARCH)) }
	_, major, err := DetectPGVersion(context.Background(), exe("pg_dump"))
	if err != nil {
		t.Fatal(err)
	}
	pgRealRun(t, &PGTool{Major: major, PgDump: exe("pg_dump"), PgRestore: exe("pg_restore"), Psql: exe("psql")})
}

// LEMI_TEST_PG_TOOLS_PKG=<scripts/extract-postgres-tools.sh 打出的包> 时，按清单流程下载（本机 HTTP）、校验、解压、自检；
// 同时设置了 LEMI_TEST_PG_ADDR 时再用装好的客户端真实跑一遍。
func TestPGInstallRealPackage(t *testing.T) {
	pkgPath := os.Getenv("LEMI_TEST_PG_TOOLS_PKG")
	if pkgPath == "" {
		t.Skip("没有设置 LEMI_TEST_PG_TOOLS_PKG")
	}
	platform, err := Platform()
	if err != nil {
		t.Skip(err)
	}
	b, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	name := filepath.Base(pkgPath)
	ver := strings.TrimPrefix(name, "postgres-client-")
	ver = ver[:strings.Index(ver, "-")]
	series := ver[:strings.Index(ver, ".")]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(b) }))
	defer srv.Close()
	m := NewManager(t.TempDir(), srv.URL)
	m.Manifest = &Manifest{Families: map[string]FamilyManifest{"postgres": {Versions: []Version{{Version: ver, Series: series, Tag: "tools-postgres-" + series,
		Files: map[string]File{platform: {Name: name, SHA256: hex.EncodeToString(sum[:])}}}}}}}
	ft, warns, err := m.ResolveFamily(context.Background(), "postgres", "PostgreSQL", series+".0", true, nil)
	if err != nil {
		t.Fatal(err, warns)
	}
	tool, err := PGToolFrom(ft)
	if err != nil {
		t.Fatal(err)
	}
	major, _ := strconv.Atoi(series)
	if v, mj, err := DetectPGVersion(context.Background(), tool.Psql); err != nil || v != ver || mj != major {
		t.Fatalf("psql --version：%s %d %v", v, mj, err)
	}
	if os.Getenv("LEMI_TEST_PG_ADDR") != "" {
		pgRealRun(t, tool)
	}
}

func pgRealRun(t *testing.T, tool *PGTool) {
	t.Helper()
	host, port, _ := strings.Cut(os.Getenv("LEMI_TEST_PG_ADDR"), ":")
	c := PGConn{Host: host, Port: atoiOr(port, 5432), User: envOr("LEMI_TEST_PG_USER", "postgres"), Password: os.Getenv("LEMI_TEST_PG_PASSWORD"),
		Database: "postgres", SSLMode: "disable"}
	ctx := context.Background()
	schema := fmt.Sprintf("lemi_pgtool_%d", time.Now().UnixNano()%1_000_000_000)
	restore := func(c PGConn, format string, in io.Reader) {
		t.Helper()
		if w, err := tool.Restore(ctx, c, format, t.TempDir(), in); err != nil {
			t.Fatal(err, w)
		}
	}
	defer tool.Restore(ctx, c, "plain", t.TempDir(), strings.NewReader(`DROP SCHEMA IF EXISTS "`+schema+`" CASCADE;`))
	restore(c, "plain", strings.NewReader(`CREATE SCHEMA "`+schema+`";
CREATE TABLE "`+schema+`".t (id int PRIMARY KEY, name text, raw bytea);
INSERT INTO "`+schema+`".t VALUES (1, 'a:b\c''d', '\x00ff'), (2, NULL, NULL);
`))
	dump := func(c PGConn, format string) []byte {
		t.Helper()
		var out bytes.Buffer
		if w, err := tool.Dump(ctx, c, PGDumpOptions{Format: format, Schemas: []string{schema}}, t.TempDir(), &out); err != nil {
			t.Fatal(err, w)
		}
		return out.Bytes()
	}
	plain := dump(c, "plain")
	if !bytes.Contains(plain, []byte("PostgreSQL database dump")) || !bytes.Contains(plain, []byte(`a:b\\c'd`)) {
		t.Fatalf("pg_dump 输出不对：%.600s", plain)
	}
	// 经本机回环地址上的临时转发（SSH 隧道、代理时走这条路）
	fc := c
	fc.Dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	if got := dump(fc, "plain"); !bytes.Contains(got, []byte(`a:b\\c'd`)) {
		t.Fatalf("经转发的 pg_dump 输出不对：%.600s", got)
	}
	custom := dump(c, "custom")
	if !bytes.HasPrefix(custom, []byte("PGDMP")) {
		t.Fatalf("custom 格式不对：%q", custom[:min(len(custom), 16)])
	}
	// 删掉再用 pg_restore 还原 custom，再导出一次应与第一次的数据段一致。
	// 客户端比服务器新时跳过：Lemi 按服务器主版本选同主版本的客户端，而新客户端的还原脚本可能带旧服务器不认识的设置
	// （例如 17+ 的 SET transaction_timeout），PostgreSQL 本身也不保证能还原到更旧的主版本。
	serverMajor := 0
	if m := regexp.MustCompile(`Dumped from database version (\d+)`).FindSubmatch(plain); m != nil {
		serverMajor, _ = strconv.Atoi(string(m[1]))
	}
	if serverMajor >= tool.Major {
		restore(c, "plain", strings.NewReader(`DROP SCHEMA "`+schema+`" CASCADE;`))
		restore(c, "custom", bytes.NewReader(custom))
		again := dump(c, "plain")
		data := func(b []byte) string {
			i := bytes.Index(b, []byte("COPY "))
			if i < 0 {
				t.Fatalf("没有 COPY 段：%.600s", b)
			}
			return string(b[i : i+bytes.Index(b[i:], []byte("\\.\n"))])
		}
		if data(again) != data(plain) {
			t.Fatalf("pg_restore 后数据不一致：\n%s\n---\n%s", data(plain), data(again))
		}
	} else {
		t.Logf("客户端 %d 比服务器 %d 新，跳过 pg_restore 往返", tool.Major, serverMajor)
	}
	// 口令错误：失败，且不会去读 ~/.pgpass 或环境变量（服务器对回环地址配置了 trust 时这一项没有意义）
	bad := c
	bad.Password = "wrong"
	if _, err := tool.Restore(ctx, bad, "plain", t.TempDir(), strings.NewReader("SELECT 1;\n")); err == nil {
		t.Fatal("口令错误应失败")
	}
}

// 安装流程：下载、校验、解压后先在本机运行一次 pg_dump --version（postgres 族的 Verify），跑不起来（glibc 太旧等）不标记为已安装。
func TestPGInstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("用 shell 脚本冒充客户端程序")
	}
	platform, err := Platform()
	if err != nil {
		t.Skip(err)
	}
	script := func(out string, code int) string {
		return fmt.Sprintf("#!/bin/sh\necho '%s'\nexit %d\n", out, code)
	}
	pkg := func(dumpOut string, code int) []byte {
		return makeTarGz(t, []entry{
			{name: "bin/", typ: tar.TypeDir, mode: 0o755},
			{name: "bin/pg_dump", typ: tar.TypeReg, body: script(dumpOut, code), mode: 0o755},
			{name: "bin/pg_restore", typ: tar.TypeReg, body: script("pg_restore (PostgreSQL) 17.2", 0), mode: 0o755},
			{name: "bin/psql", typ: tar.TypeReg, body: script("psql (PostgreSQL) 17.2", 0), mode: 0o755},
			{name: "lib/libpq.so.5", typ: tar.TypeReg, body: "lib", mode: 0o644},
			{name: "licenses/libssl3.copyright", typ: tar.TypeReg, body: "Apache-2.0", mode: 0o644},
			{name: "LICENSE", typ: tar.TypeReg, body: "PostgreSQL License", mode: 0o644},
		})
	}
	good := pkg("pg_dump (PostgreSQL) 17.2 (Debian 17.2-1.pgdg120+1)", 0)
	// 真实输出是 version `GLIBC_2.38' not found，这里去掉引号以便放进 shell 单引号字符串
	broken := pkg("pg_dump: /lib/x86_64-linux-gnu/libc.so.6: version GLIBC_2.38 not found (required by pg_dump)", 1)
	wrong := pkg("pg_dump (PostgreSQL) 16.9", 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tools-postgres-17/good.tar.gz":
			w.Write(good)
		case "/tools-postgres-17/broken.tar.gz":
			w.Write(broken)
		case "/tools-postgres-17/wrong.tar.gz":
			w.Write(wrong)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	manifest := func(name string, body []byte) *Manifest {
		sum := sha256.Sum256(body)
		return &Manifest{Families: map[string]FamilyManifest{"postgres": {Versions: []Version{{Version: "17.2", Series: "17", Tag: "tools-postgres-17",
			Files: map[string]File{platform: {Name: name, SHA256: hex.EncodeToString(sum[:])}}}}}}}
	}
	m := NewManager(t.TempDir(), srv.URL)
	m.Manifest = manifest("good.tar.gz", good)
	ft, _, err := m.ResolveFamily(context.Background(), "postgres", "PostgreSQL", "17.4", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool, err := PGToolFrom(ft)
	if err != nil || tool.Version != "17.2" || tool.Major != 17 || !strings.HasPrefix(tool.PgDump, m.Dir) {
		t.Fatalf("%+v %v", tool, err)
	}
	for name, body := range map[string][]byte{"broken.tar.gz": broken, "wrong.tar.gz": wrong} {
		m2 := NewManager(t.TempDir(), srv.URL)
		m2.Manifest = manifest(name, body)
		_, _, err := m2.ResolveFamily(context.Background(), "postgres", "PostgreSQL", "17.4", true, nil)
		if err == nil {
			t.Fatalf("%s：应报错", name)
		}
		if name == "broken.tar.gz" && !strings.Contains(err.Error(), "GLIBC_2.38") {
			t.Fatalf("错误里应带上程序的输出：%v", err)
		}
		v := m2.Manifest.FindIn("postgres", "17.2")
		if m2.InstalledFamily("postgres", v, platform) != nil {
			t.Fatalf("%s：自检失败不应标记为已安装", name)
		}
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
