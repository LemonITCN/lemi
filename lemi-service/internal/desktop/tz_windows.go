//go:build windows

package desktop

import "golang.org/x/sys/windows/registry"

// systemTimezone Windows：注册表 HKLM\SYSTEM\CurrentControlSet\Control\TimeZoneInformation 的 TimeZoneKeyName
// （例如 China Standard Time），按 CLDR windowsZones 换成 IANA 名。
func systemTimezone() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\TimeZoneInformation`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	name, _, err := k.GetStringValue("TimeZoneKeyName")
	if err != nil {
		return ""
	}
	return windowsToIANA(name)
}
