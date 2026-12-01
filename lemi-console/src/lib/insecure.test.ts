import { describe, expect, it } from 'vitest'
import { isPlainHttpPublic } from './insecure'

describe('isPlainHttpPublic', () => {
  it('https 一律不警告（不管是 Lemi 自己还是反向代理提供的）', () => {
    for (const h of ['lemi.example.com', '8.8.8.8', '[2001:db8::1]', 'localhost']) {
      expect(isPlainHttpPublic('https:', h)).toBe(false)
    }
  })

  it('http 访问公网地址要警告', () => {
    for (const h of ['lemi.example.com', 'lemi.example.com.', '8.8.8.8', '172.32.0.1', '[2001:db8::1]', '[::ffff:808:808]', 'nas']) {
      expect(isPlainHttpPublic('http:', h), h).toBe(true)
    }
  })

  it('http 访问本机与内网地址不警告', () => {
    const local = [
      'localhost', 'LOCALHOST', 'app.localhost', 'nas.local',
      '127.0.0.1', '10.1.2.3', '172.16.0.1', '172.31.255.255', '192.168.1.10', '169.254.1.1',
      '[::1]', '[fd12:3456::1]', '[fc00::1]', '[fe80::1]', '[::ffff:c0a8:101]', '[::ffff:192.168.1.1]',
    ]
    for (const h of local) {
      expect(isPlainHttpPublic('http:', h), h).toBe(false)
    }
  })
})
