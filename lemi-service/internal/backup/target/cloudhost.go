package target

import "regexp"

// 云厂商对象存储的官方端点（与 cosOptionsFrom、ossEndpointFrom 拼出的地址一致）。这些域名由厂商的 DNS 管理，
// 在厂商自己的服务器上会解析成内网地址走内网：
//   - 腾讯云 COS：同地域的 CVM 上 <存储桶>.cos.<地域>.myqcloud.com 解析到 169.254.0.x 等内网地址；
//   - 阿里云 OSS：内网端点 oss-<地域>-internal.aliyuncs.com 解析到 100.x 地址。
//
// 出站检查对它们放行厂商内网（netsafe.BlockedCloudIP），否则在同地域云服务器上连不上。
// 只匹配结构固定的官方域名：同一后缀下别的服务（例如内网负载均衡）的域名用户可以让它解析到自己指定的内网地址，不能放行。
var (
	cosHostRe = regexp.MustCompile(`^([a-z0-9][a-z0-9-]*-[0-9]+\.)?cos\.[a-z0-9][a-z0-9-]{1,62}\.myqcloud\.com$`)
	ossHostRe = regexp.MustCompile(`^([a-z0-9][a-z0-9-]{1,61}[a-z0-9]\.)?oss-[a-z0-9][a-z0-9-]{1,62}\.aliyuncs\.com$`)
)

// CloudStorageHost 判断主机名（小写、不带端口）是不是对象存储的官方端点，供 netsafe.Egress.CloudHost 使用。
func CloudStorageHost(host string) bool {
	return cosHostRe.MatchString(host) || ossHostRe.MatchString(host)
}
