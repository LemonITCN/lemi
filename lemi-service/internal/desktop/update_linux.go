//go:build linux

package desktop

import "golang.org/x/sys/unix"

// exchangePaths 原子交换两个路径（renameat2 RENAME_EXCHANGE；内核或文件系统不支持时返回错误，由调用方改用两次改名）。
func exchangePaths(a, b string) error {
	return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
}
