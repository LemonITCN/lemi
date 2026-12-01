package netsafe

import (
	"errors"
	"net/netip"
	"testing"
)

func TestBlockedCloudIP(t *testing.T) {
	// 厂商内网：腾讯云 COS 同地域解析到 169.254.0.x，阿里云 OSS 内网端点解析到 100.x
	for _, s := range []string{"169.254.0.49", "100.118.28.50", "10.0.0.1", "172.16.0.1", "192.168.1.1", "fd00::1", "1.12.0.1", "::ffff:169.254.0.49"} {
		if BlockedCloudIP(netip.MustParseAddr(s)) {
			t.Errorf("%s 应当放行", s)
		}
	}
	// 回环、元数据（含腾讯云 169.254.0.23、阿里云 100.100.100.200）、未指定、组播、其他保留地址照样拦截
	for _, s := range []string{"127.0.0.1", "::1", "169.254.169.254", "169.254.0.23", "169.254.170.2", "100.100.100.200", "100.96.0.96",
		"0.0.0.0", "224.0.0.1", "fe80::1", "192.0.2.1", "240.0.0.1", "::ffff:127.0.0.1"} {
		if !BlockedCloudIP(netip.MustParseAddr(s)) {
			t.Errorf("%s 应当拦截", s)
		}
	}
}

func TestMetadataAlwaysBlocked(t *testing.T) {
	for _, s := range []string{"169.254.0.23", "100.96.0.96", "169.254.169.254", "100.100.100.200"} {
		if !BlockedIP(netip.MustParseAddr(s), true) {
			t.Errorf("允许内网时 %s 也应拦截", s)
		}
	}
}

func TestControlForCloudHost(t *testing.T) {
	cloud := func(h string) bool { return h == "b-1250000000.cos.ap-beijing.myqcloud.com" }
	off := Egress{CloudHost: cloud}
	check := func(e Egress, host, addr string) error { return e.controlFor(host)("tcp4", addr, nil) }

	// 官方端点解析到厂商内网：放行；主机名大小写、结尾的点不影响
	for _, h := range []string{"b-1250000000.cos.ap-beijing.myqcloud.com", "B-1250000000.COS.ap-beijing.myqcloud.com."} {
		if err := check(off, h, "169.254.0.49:443"); err != nil {
			t.Errorf("%s → 169.254.0.49 应当放行：%v", h, err)
		}
	}
	// 官方端点也不能连回环与元数据
	for _, a := range []string{"127.0.0.1:443", "169.254.0.23:80"} {
		if err := check(off, "b-1250000000.cos.ap-beijing.myqcloud.com", a); !errors.Is(err, ErrBlocked) {
			t.Errorf("官方端点 → %s 应当拦截：%v", a, err)
		}
	}
	// 其他域名解析到内网：拦截
	if err := check(off, "evil.example.com", "169.254.0.49:443"); !errors.Is(err, ErrBlocked) {
		t.Errorf("其他域名 → 内网应当拦截：%v", err)
	}
	// 允许访问内网时按原规则：内网放行，元数据仍拦截
	on := Egress{AllowPrivate: func() bool { return true }, CloudHost: cloud}
	if err := check(on, "nas.example.com", "192.168.1.5:443"); err != nil {
		t.Errorf("允许内网时应当放行：%v", err)
	}
	if err := check(on, "b-1250000000.cos.ap-beijing.myqcloud.com", "169.254.169.254:80"); !errors.Is(err, ErrBlocked) {
		t.Errorf("允许内网时元数据也应拦截：%v", err)
	}
}
