package desktop

import (
	"strings"
	"time"
)

// 本机时区（core.hello 的 timezone，docs/desktop.md §4.3）：三端把它当作定时备份、健康检查等时区设置的默认值。
// macOS / Linux 先看 TZ 环境变量，再看 /etc/localtime 链接到的时区文件（Debian 系再看 /etc/timezone）；
// Windows 读注册表的 TimeZoneKeyName，按 CLDR windowsZones 换成 IANA 名（tz_windows_zones.go）。都取不到时为 "UTC" 且 guessed。

// localTimezone 本机的 IANA 时区名；取不到时返回 "UTC" 与 guessed = true。
func localTimezone() (name string, guessed bool) {
	if n := systemTimezone(); n != "" {
		return n, false
	}
	return "UTC", true
}

// ianaName 规范化并校验 IANA 时区名：去掉 TZ 写法开头的「:」、时区文件路径里 zoneinfo/ 之前的部分与 posix/、right/ 前缀，
// 必须是能加载的时区（POSIX 规则写法如 CST-8 不算）；UTC 的各种别名统一成 "UTC"。不合格返回空串。
func ianaName(s string) string {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), ":"))
	if i := strings.LastIndex(s, "zoneinfo/"); i >= 0 {
		s = s[i+len("zoneinfo/"):]
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "posix/"), "right/")
	if s == "" || s == "Local" || strings.HasPrefix(s, "/") || strings.Contains(s, "..") || strings.ContainsAny(s, " \t\n") {
		return ""
	}
	if _, err := time.LoadLocation(s); err != nil {
		return ""
	}
	switch s {
	case "Etc/UTC", "Etc/UCT", "Etc/Universal", "Etc/Zulu", "UCT", "Universal", "Zulu":
		return "UTC"
	}
	return s
}

// windowsToIANA Windows 时区名（注册表 TimeZoneKeyName，例如 China Standard Time）→ IANA 名；不认识返回空串。
func windowsToIANA(name string) string {
	iana, ok := windowsZones[strings.TrimSpace(name)]
	if !ok {
		return ""
	}
	return ianaName(iana)
}
