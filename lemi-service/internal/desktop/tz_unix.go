//go:build !windows

package desktop

import (
	"os"
	"path/filepath"
	"strings"
)

// systemTimezone macOS / Linux：TZ 环境变量（设了但为空表示 UTC）→ /etc/localtime 链接到的时区文件 → /etc/timezone（Debian 系，
// /etc/localtime 是拷贝而不是链接时）。先看 /etc/localtime 直接指向的名字（用户选的那个）：有的系统用链接表示「并到别处的时区」，
// 一路追到底会把 Europe/Amsterdam 之类报成别的城市；直接指向的不是时区文件（中间还隔着一层链接）时才追到底。
func systemTimezone() string {
	if v, ok := os.LookupEnv("TZ"); ok {
		if strings.TrimSpace(v) == "" {
			return "UTC"
		}
		if n := ianaName(v); n != "" {
			return n
		}
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if n := ianaName(target); n != "" {
			return n
		}
		if real, err := filepath.EvalSymlinks("/etc/localtime"); err == nil && strings.Contains(real, "zoneinfo/") {
			if n := ianaName(real); n != "" {
				return n
			}
		}
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil {
		if n := ianaName(string(b)); n != "" {
			return n
		}
	}
	return ""
}
