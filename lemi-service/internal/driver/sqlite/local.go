package sqlite

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// 本机文件连接（docs/desktop.md §5.3）：原生客户端的本机内核可以就地读写电脑上任意位置的 SQLite 文件，不复制。
// 连接参数 file_mode = "local_path" + path（绝对路径）。只有 SQLiteEnv.LocalPaths 为真（原生客户端的本机内核）时能打开，
// 服务器版（lemi serve）一律拒绝；谁能创建这种连接、谁看得见由 conns 决定。

// FileModeLocalPath 连接参数 file_mode 的取值：就地打开本机文件。
const FileModeLocalPath = "local_path"

// 本机文件连接的错误码（界面按 errors.<code> 取文案）。
const (
	CodeLocalOnlyForbidden = "local_only_forbidden"  // 不是本机内核 / 不是进程内的本机所有者
	CodeNotSQLiteFile      = "not_sqlite_file"       // 文件头不是 SQLite 3
	CodePathInvalid        = "sqlite_path_invalid"   // 不是绝对路径、不是普通文件（目录、设备等）、无法访问
	CodePathForbidden      = "sqlite_path_forbidden" // 在 Lemi 自己的数据目录里
	CodeFileMissing        = "sqlite_file_missing"   // 文件不存在或已被移动
)

// LocalPathError 本机文件不能打开；Code 是给界面的错误码。
type LocalPathError struct {
	Code    string
	Message string
}

func (e *LocalPathError) Error() string { return e.Message }

// IsLocalPath 连接参数是不是本机文件连接。
func IsLocalPath(params map[string]any) bool {
	v, _ := params["file_mode"].(string)
	return v == FileModeLocalPath
}

// ResolveLocalPath 检查本机文件并返回真实路径：绝对路径 → 解析符号链接 → 必须是普通文件 → 不在受保护目录（Lemi 的数据目录）里 →
// 文件头是 SQLite 3（空文件例外：新建的空库）。每次打开连接都重新检查（文件可能已被换成别的东西）。
func ResolveLocalPath(env driver.SQLiteEnv, p string) (string, error) {
	if !env.LocalPaths {
		return "", &LocalPathError{Code: CodeLocalOnlyForbidden, Message: "这个连接直接打开本机文件，只能在这台电脑上的 Lemi 客户端里使用"}
	}
	p = strings.TrimSpace(p)
	if p == "" || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) {
		return "", &LocalPathError{Code: CodePathInvalid, Message: "请选择电脑上的 SQLite 文件（需要完整路径）"}
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &LocalPathError{Code: CodeFileMissing, Message: "找不到文件 " + p + "，可能已被移动或删除"}
		}
		return "", &LocalPathError{Code: CodePathInvalid, Message: "无法访问文件：" + err.Error()}
	}
	fi, err := os.Stat(real)
	if err != nil {
		return "", &LocalPathError{Code: CodePathInvalid, Message: "无法访问文件：" + err.Error()}
	}
	if !fi.Mode().IsRegular() {
		return "", &LocalPathError{Code: CodePathInvalid, Message: "这个路径不是普通文件（可能是文件夹或设备）"}
	}
	for _, d := range env.ProtectedDirs {
		if strings.TrimSpace(d) == "" {
			continue
		}
		base, err := filepath.EvalSymlinks(d)
		if err != nil {
			base = filepath.Clean(d)
		}
		if within(base, real) {
			return "", &LocalPathError{Code: CodePathForbidden, Message: "不能打开 Lemi 自己数据目录里的文件"}
		}
	}
	f, err := os.Open(real)
	if err != nil {
		return "", &LocalPathError{Code: CodePathInvalid, Message: "无法读取文件：" + err.Error()}
	}
	_ = f.Close()
	if err := CheckHeader(real); err != nil {
		return "", &LocalPathError{Code: CodeNotSQLiteFile, Message: "这不是 SQLite 数据库文件"}
	}
	return real, nil
}
