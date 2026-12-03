//go:build windows

package desktop

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// waitProcessExit 等进程退出（打开句柄后等待，进程号被复用也不会认错），到 deadline 还在运行返回 false。
func waitProcessExit(pid int, deadline time.Time) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return true // 进程已经不在了
	}
	defer windows.CloseHandle(h)
	ms := time.Until(deadline).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	ev, err := windows.WaitForSingleObject(h, uint32(ms))
	return err == nil && ev == windows.WAIT_OBJECT_0
}

// runInstaller 静默运行安装程序并等它结束（安装日志在 <数据目录>/logs/update-setup.log）。
func (h *updateHelper) runInstaller() error {
	cmd := exec.Command(h.pkg, installerArgs(filepath.Join(h.data, logsDirName, "update-setup.log"))...)
	cmd.Dir = filepath.Dir(h.pkg)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("安装程序没有成功：%v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// hideConsole 从没有控制台的替换程序里运行命令行程序时不弹出控制台窗口。
func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
