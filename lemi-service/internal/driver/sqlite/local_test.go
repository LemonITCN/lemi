package sqlite

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

func mkdb(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
}

func code(err error) string {
	var le *LocalPathError
	if errors.As(err, &le) {
		return le.Code
	}
	return ""
}

func TestResolveLocalPath(t *testing.T) {
	dir := t.TempDir()
	protected := filepath.Join(dir, "lemi-data")
	_ = os.MkdirAll(filepath.Join(protected, "kernel"), 0o700)
	files := filepath.Join(dir, "docs")
	_ = os.MkdirAll(files, 0o700)
	env := driver.SQLiteEnv{LocalPaths: true, ProtectedDirs: []string{protected}}

	good := filepath.Join(files, "shop.sqlite")
	mkdb(t, good)
	real, err := ResolveLocalPath(env, good)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(good)
	if real != want {
		t.Fatalf("应返回真实路径：%s，应为 %s", real, want)
	}
	// 服务器版（没有打开本机文件连接）一律拒绝
	if _, err := ResolveLocalPath(driver.SQLiteEnv{}, good); code(err) != CodeLocalOnlyForbidden {
		t.Fatalf("服务器版应拒绝：%v", err)
	}
	// 新建的空库（0 字节）可以
	empty := filepath.Join(files, "new.db")
	_ = os.WriteFile(empty, nil, 0o644)
	if _, err := ResolveLocalPath(env, empty); err != nil {
		t.Fatalf("空文件应当作新库：%v", err)
	}
	txt := filepath.Join(files, "notes.txt")
	_ = os.WriteFile(txt, []byte("hello, not a database file at all"), 0o644)
	inKernel := filepath.Join(protected, "kernel", "lemi.db")
	mkdb(t, inKernel)
	cases := map[string]string{
		txt:                             CodeNotSQLiteFile,
		files:                           CodePathInvalid,
		filepath.Join(files, "nope.db"): CodeFileMissing,
		"shop.sqlite":                   CodePathInvalid,
		"":                              CodePathInvalid,
		inKernel:                        CodePathForbidden,
		filepath.Join(files, "..", "lemi-data", "kernel", "lemi.db"): CodePathForbidden,
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(files, "evil.db")
		if err := os.Symlink(inKernel, link); err == nil {
			cases[link] = CodePathForbidden // 符号链接指向数据目录里的文件
		}
		cases["/dev/null"] = CodePathInvalid
	}
	for p, want := range cases {
		if _, err := ResolveLocalPath(env, p); code(err) != want {
			t.Errorf("ResolveLocalPath(%q) = %v，应为 %s", p, err, want)
		}
	}
	// 打开：本机文件连接就地读写
	c, err := (&Driver{}).Open(t.Context(), &driver.ConnConfig{ID: "x", Params: map[string]any{"file_mode": FileModeLocalPath, "path": good}, SQLite: env})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.(*Conn).Path() != want {
		t.Fatalf("打开的文件：%s", c.(*Conn).Path())
	}
	if _, err := (&Driver{}).Open(t.Context(), &driver.ConnConfig{ID: "y", Params: map[string]any{"file_mode": FileModeLocalPath, "path": good}, SQLite: driver.SQLiteEnv{}}); code(err) != CodeLocalOnlyForbidden {
		t.Fatalf("服务器版打开本机文件连接应拒绝：%v", err)
	}
}
