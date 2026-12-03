//go:build !windows

package desktop

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// waitProcessExit 等进程退出（kill(pid, 0) 轮询），到 deadline 还在运行返回 false。
func waitProcessExit(pid int, deadline time.Time) bool {
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (h *updateHelper) runInstaller() error {
	return errors.New("安装程序只能在 Windows 上运行")
}

func hideConsole(*exec.Cmd) {}
