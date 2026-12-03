package desktop

import (
	"runtime"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // Windows 的 CI 上没有系统时区库
)

func TestIANAName(t *testing.T) {
	cases := map[string]string{
		"Asia/Shanghai":                              "Asia/Shanghai",
		":Asia/Shanghai":                             "Asia/Shanghai",
		" Europe/Berlin\n":                           "Europe/Berlin",
		"/usr/share/zoneinfo/Asia/Tokyo":             "Asia/Tokyo",
		"/var/db/timezone/zoneinfo/America/New_York": "America/New_York",
		"../usr/share/zoneinfo/Europe/London":        "Europe/London",
		"/usr/share/zoneinfo/posix/Asia/Kolkata":     "Asia/Kolkata",
		"/usr/share/zoneinfo/right/Asia/Tokyo":       "Asia/Tokyo",
		"Etc/UTC":                                    "UTC",
		"/usr/share/zoneinfo/Etc/UTC":                "UTC",
		"UTC":                                        "UTC",
		"CST-8":                                      "",
		"Local":                                      "",
		"":                                           "",
		"Not/AZone":                                  "",
		"../../etc/passwd":                           "",
		"/etc/localtime":                             "",
	}
	for in, want := range cases {
		if got := ianaName(in); got != want {
			t.Errorf("ianaName(%q) = %q，应为 %q", in, got, want)
		}
	}
}

func TestWindowsZones(t *testing.T) {
	if len(windowsZones) < 130 {
		t.Fatalf("映射表不完整：%d 项", len(windowsZones))
	}
	for win, iana := range windowsZones {
		if _, err := time.LoadLocation(iana); err != nil {
			t.Errorf("%s → %s 加载不了：%v", win, iana, err)
		}
	}
	for win, want := range map[string]string{
		"China Standard Time":       "Asia/Shanghai",
		"Tokyo Standard Time":       "Asia/Tokyo",
		"Pacific Standard Time":     "America/Los_Angeles",
		"Eastern Standard Time":     "America/New_York",
		"W. Europe Standard Time":   "Europe/Berlin",
		"GMT Standard Time":         "Europe/London",
		"India Standard Time":       "Asia/Kolkata",
		"Nepal Standard Time":       "Asia/Kathmandu",
		"Myanmar Standard Time":     "Asia/Yangon",
		"FLE Standard Time":         "Europe/Kyiv",
		"Greenwich Standard Time":   "Atlantic/Reykjavik", // 被并到别处的时区保持原名
		"AUS Eastern Standard Time": "Australia/Sydney",
		"UTC":                       "UTC",
		" China Standard Time ":     "Asia/Shanghai",
	} {
		if got := windowsToIANA(win); got != want {
			t.Errorf("windowsToIANA(%q) = %q，应为 %q", win, got, want)
		}
	}
	if windowsToIANA("Mars Standard Time") != "" {
		t.Error("不认识的 Windows 时区应返回空串")
	}
	// CLDR 的旧写法都换成了 IANA 现行的名字
	for _, old := range []string{"Asia/Calcutta", "Asia/Katmandu", "Asia/Rangoon", "America/Godthab", "America/Buenos_Aires", "America/Indianapolis", "Europe/Kiev"} {
		for win, iana := range windowsZones {
			if iana == old {
				t.Errorf("%s 还是旧写法 %s", win, old)
			}
		}
	}
}

func TestLocalTimezone(t *testing.T) {
	name, guessed := localTimezone()
	if name == "" || (guessed && name != "UTC") {
		t.Fatalf("本机时区：%q guessed=%v", name, guessed)
	}
	if _, err := time.LoadLocation(name); err != nil {
		t.Fatalf("本机时区加载不了：%q", name)
	}
	if runtime.GOOS == "windows" {
		return // Windows 不看 TZ
	}
	t.Setenv("TZ", "America/Sao_Paulo")
	if n, g := localTimezone(); n != "America/Sao_Paulo" || g {
		t.Fatalf("TZ 应优先：%q %v", n, g)
	}
	t.Setenv("TZ", ":Asia/Tokyo")
	if n, _ := localTimezone(); n != "Asia/Tokyo" {
		t.Fatalf("TZ 带冒号：%q", n)
	}
	t.Setenv("TZ", "")
	if n, g := localTimezone(); n != "UTC" || g {
		t.Fatalf("TZ 设了但为空表示 UTC：%q %v", n, g)
	}
	t.Setenv("TZ", "CST-8")
	if n, _ := localTimezone(); strings.Contains(n, "CST") {
		t.Fatalf("POSIX 规则写法不是 IANA 名，应改看系统设置：%q", n)
	}
}
