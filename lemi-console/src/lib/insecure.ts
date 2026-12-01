// 浏览器是否正以明文 HTTP 访问公网地址（顶部红色警告用）。
//
// 只看浏览器地址栏：https 一律不警告，不管 HTTPS 由 Lemi 自己、Nginx/Caddy 反向代理还是 CDN 提供；
// http 访问本机、内网地址、localhost / *.local 也不警告。

export function isPlainHttpPublic(protocol: string, hostname: string): boolean {
  if (protocol !== 'http:') return false
  const host = hostname.toLowerCase().replace(/^\[|\]$/g, '').replace(/\.$/, '')
  if (host === 'localhost' || host.endsWith('.localhost') || host.endsWith('.local')) return false
  const v4 = parseIPv4(host)
  if (v4) return !isLocalIPv4(v4)
  if (host.includes(':')) return !isLocalIPv6(host)
  return true
}

function parseIPv4(s: string): number[] | null {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(s)
  if (!m) return null
  const p = m.slice(1).map(Number)
  return p.every((n) => n <= 255) ? p : null
}

// 回环、私有网段、链路本地（与服务端 netip 的 IsLoopback / IsPrivate / IsLinkLocalUnicast 一致）
function isLocalIPv4([a, b]: number[]): boolean {
  return a === 127 || a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168) || (a === 169 && b === 254)
}

function isLocalIPv6(s: string): boolean {
  if (s === '::1') return true
  // IPv4 映射地址：浏览器写成 ::ffff:c0a8:101，也可能是 ::ffff:192.168.1.1
  const mapped = /^::ffff:(.+)$/.exec(s)
  if (mapped) {
    const tail = mapped[1]
    const dotted = parseIPv4(tail)
    if (dotted) return isLocalIPv4(dotted)
    const hex = /^([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(tail)
    if (hex) {
      const hi = parseInt(hex[1], 16)
      const lo = parseInt(hex[2], 16)
      return isLocalIPv4([hi >> 8, hi & 255, lo >> 8, lo & 255])
    }
    return false
  }
  const first = parseInt(s.split(':')[0] || '0', 16)
  // fc00::/7 唯一本地地址、fe80::/10 链路本地
  return (first & 0xfe00) === 0xfc00 || (first & 0xffc0) === 0xfe80
}
