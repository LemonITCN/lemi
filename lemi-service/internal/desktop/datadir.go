package desktop

import (
	"os"
	"path/filepath"
	"runtime"
)

// DefaultDataDir 客户端的默认数据目录（docs/desktop.md §2.3），和同机的 lemi 服务器版分开。
func DefaultDataDir() string {
	switch runtime.GOOS {
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "Library", "Application Support", "LemiDesktop")
		}
	case "windows":
		if p := os.Getenv("LOCALAPPDATA"); p != "" {
			return filepath.Join(p, "LemiDesktop")
		}
		if p, err := os.UserConfigDir(); err == nil {
			return filepath.Join(p, "LemiDesktop")
		}
	default:
		if x := os.Getenv("XDG_DATA_HOME"); x != "" && filepath.IsAbs(x) {
			return filepath.Join(x, "lemi-desktop")
		}
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, ".local", "share", "lemi-desktop")
		}
	}
	return "lemi-desktop-data"
}

// 数据目录布局：
//
//	<数据目录>/
//	  kernel/        本机内核的数据目录（结构同 spec §3.1）
//	  client.json    客户端设置与远程服务器清单（不含任何密钥）
//	  secrets.db     远程服务器的会话令牌、受信证书指纹（加密，0600）
//	  logs/          核心日志
//	  desktop.lock   单实例锁
const (
	kernelDirName  = "kernel"
	clientFileName = "client.json"
	secretsName    = "secrets.db"
	logsDirName    = "logs"
	lockName       = "desktop.lock"
)

// writeFileAtomic 写同目录临时文件再改名：失败不留半截文件。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}
