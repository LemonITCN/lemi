// Redis 键视图与对话框的纯逻辑（不依赖 Vue，vitest 直接测）：类型归类、查看命令、单元格与字节、图片识别、
// 提交前补全变更（列表删除带上旧值做核对）、新建键的参数。接口约定见 docs/drivers/redis.md §8、§10。
import type { Cell, ResultColumn } from '@/lib/meta'
import { b64ToBytes, isBin, isTrunc } from '@/modules/grid/model'
import { keyArg } from './syntax'

export type KeyKind = 'string' | 'hash' | 'list' | 'set' | 'zset' | 'stream' | 'json' | 'other'

/** TYPE 的结果归类（ReJSON-RL 为 json，模块类型等为 other）。 */
export function keyKind(type: string | undefined): KeyKind {
  switch (type) {
    case 'string': case 'hash': case 'list': case 'set': case 'zset': case 'stream': return type
    case 'ReJSON-RL': return 'json'
  }
  return 'other'
}

/** 有表格（多行）的类型。 */
export const COLLECTION_KINDS = new Set<KeyKind>(['hash', 'list', 'set', 'zset', 'stream'])

/** 新建键可选的类型（与 /actions new_key 的 type 一致）。 */
export const NEW_KEY_TYPES = ['string', 'hash', 'list', 'set', 'zset', 'stream', 'ReJSON-RL'] as const

/** 在控制台里查看这个键的命令（键名按 §5 的编码，写成控制台参数）。 */
export function readCommand(kind: KeyKind, key: string): string {
  const k = keyArg(key)
  switch (kind) {
    case 'string': return `GET ${k}`
    case 'hash': return `HSCAN ${k} 0 COUNT 100`
    case 'list': return `LRANGE ${k} 0 99`
    case 'set': return `SSCAN ${k} 0 COUNT 100`
    case 'zset': return `ZRANGE ${k} 0 99 WITHSCORES`
    case 'stream': return `XRANGE ${k} - + COUNT 100`
    case 'json': return `JSON.GET ${k} $`
  }
  return `TYPE ${k}`
}

// ---------- 单元格与字节 ----------

const enc = new TextEncoder()

export function utf8Bytes(s: string): Uint8Array { return enc.encode(s) }

/** 严格按 UTF-8 解码，不是合法 UTF-8 时返回 null。 */
export function decodeUtf8(b: Uint8Array): string | null {
  try { return new TextDecoder('utf-8', { fatal: true }).decode(b) } catch { return null }
}

/** 单元格的字节（字符串按 UTF-8，$bin 解 base64，$trunc 为已有部分）；NULL 等返回 null。 */
export function cellBytes(v: Cell | undefined): Uint8Array | null {
  if (typeof v === 'string') return utf8Bytes(v)
  if (isBin(v)) return b64ToBytes(v.$bin)
  if (isTrunc(v)) return utf8Bytes(v.$trunc)
  return null
}

/** 值是否只加载了一部分（被截断的文本，或 $bin 的 len 大于已有字节数）。 */
export function isPartial(v: Cell | undefined): boolean {
  if (isTrunc(v)) return true
  if (isBin(v)) return b64ToBytes(v.$bin).length < v.len
  return false
}

/** 值的完整字节数（截断时为服务端给的 len）。 */
export function fullLength(v: Cell | undefined): number {
  if (isTrunc(v) || isBin(v)) return v.len
  if (typeof v === 'string') return utf8Bytes(v).length
  return 0
}

export function bytesToB64(b: Uint8Array): string {
  let s = ''
  for (let i = 0; i < b.length; i += 0x8000) s += String.fromCharCode(...b.subarray(i, i + 0x8000))
  return btoa(s)
}

/** 字节写成单元格：合法 UTF-8 为字符串，否则 $bin。 */
export function bytesToCell(b: Uint8Array): Cell {
  const s = decodeUtf8(b)
  return s !== null ? s : { $bin: bytesToB64(b), len: b.length }
}

/** 十六进制编辑框的内容 → 字节（空白分隔；不是成对的十六进制返回 null）。 */
export function parseHexText(text: string): Uint8Array | null {
  const h = text.replace(/\s+/g, '').replace(/^0x/i, '')
  if (!/^([0-9a-fA-F]{2})*$/.test(h)) return null
  const out = new Uint8Array(h.length / 2)
  for (let i = 0; i < out.length; i++) out[i] = parseInt(h.slice(i * 2, i * 2 + 2), 16)
  return out
}

/** 字节写成十六进制编辑框的内容：每 16 字节一行，字节之间空格。 */
export function hexText(b: Uint8Array): string {
  const lines: string[] = []
  for (let i = 0; i < b.length; i += 16) {
    lines.push(Array.from(b.subarray(i, i + 16), (x) => x.toString(16).padStart(2, '0').toUpperCase()).join(' '))
  }
  return lines.join('\n')
}

/** 按文件头识别图片（PNG、JPEG、GIF、WebP），不是图片返回空串。 */
export function imageMime(b: Uint8Array): string {
  const at = (i: number, ...xs: number[]) => xs.every((x, j) => b[i + j] === x)
  if (at(0, 0x89, 0x50, 0x4e, 0x47)) return 'image/png'
  if (at(0, 0xff, 0xd8, 0xff)) return 'image/jpeg'
  if (at(0, 0x47, 0x49, 0x46, 0x38)) return 'image/gif'
  if (at(0, 0x52, 0x49, 0x46, 0x46) && at(8, 0x57, 0x45, 0x42, 0x50)) return 'image/webp'
  return ''
}

/** 文本是不是 JSON 对象或数组（字符串视图默认是否切到 JSON）。 */
export function looksLikeJSON(s: string): boolean {
  const t = s.trim()
  if (!(t.startsWith('{') && t.endsWith('}')) && !(t.startsWith('[') && t.endsWith(']'))) return false
  try { JSON.parse(t); return true } catch { return false }
}

// ---------- 提交 ----------

export interface ChangeReq { op: string; key?: Record<string, any>; set?: Record<string, any>; old?: Record<string, any>; values?: Record<string, any>; args?: Record<string, any> }

/**
 * 表格编辑生成的变更（modules/grid/model 的 buildChanges）在提交前按类型补全：列表的删除按位置进行，
 * 带上这一行原来的值让服务端核对（位置上的元素已经变了就报冲突，不会删错）。
 */
export function prepareChanges(kind: KeyKind, changes: ChangeReq[], columns: ResultColumn[], rows: Cell[][]): ChangeReq[] {
  if (kind !== 'list') return changes
  const ci = columns.findIndex((c) => (c.origin || c.name) === 'index')
  const vi = columns.findIndex((c) => (c.origin || c.name) === 'value')
  if (ci < 0 || vi < 0) return changes
  const byIndex = new Map(rows.map((r) => [String(r[ci]), r[vi]]))
  return changes.map((ch) => {
    if (ch.op !== 'delete' || !ch.key) return ch
    const old = byIndex.get(String(ch.key.index))
    return old === undefined || isPartial(old) ? ch : { ...ch, old: { value: old } }
  })
}

// ---------- 新建键 ----------

export interface PairRow { a: string; b: string }

/**
 * 新建键对话框的值 → /actions new_key 的 value（docs/drivers/redis.md §10）：string 原文；hash、stream 为 JSON 对象；
 * list、set 为 JSON 数组；zset 为 {成员: 分数}；ReJSON 为 JSON 文本。值不合法时抛错，message 为词条键。
 */
export function newKeyValue(type: string, o: { text: string; pairs: PairRow[]; lines: string }): string {
  switch (type) {
    case 'string': return o.text
    case 'ReJSON-RL': {
      try { JSON.parse(o.text) } catch { throw new Error('redis.newKey.badJson') }
      return o.text.trim()
    }
    case 'hash': case 'stream': {
      const rows = o.pairs.filter((p) => p.a !== '' || p.b !== '')
      if (!rows.length) throw new Error('redis.newKey.needValue')
      for (const p of rows) if (p.a === '') throw new Error('redis.newKey.needField')
      // 自己拼 JSON 对象的文本：字段按填写的顺序（JS 对象会把整数样的字段名排到前面），服务端按原文顺序写入
      return '{' + rows.map((p) => JSON.stringify(p.a) + ':' + JSON.stringify(p.b)).join(',') + '}'
    }
    case 'zset': {
      const rows = o.pairs.filter((p) => p.a !== '' || p.b !== '')
      if (!rows.length) throw new Error('redis.newKey.needValue')
      const obj: Record<string, number> = {}
      for (const p of rows) {
        const n = Number(p.b.trim())
        if (p.b.trim() === '' || !Number.isFinite(n)) throw new Error('redis.newKey.badScore')
        obj[p.a] = n
      }
      return JSON.stringify(obj)
    }
    case 'list': case 'set': {
      const items = o.lines.split(/\r?\n/).filter((l) => l !== '')
      if (!items.length) throw new Error('redis.newKey.needValue')
      return JSON.stringify(items)
    }
  }
  return o.text
}

// ---------- Stream 消费组 ----------

export interface StreamConsumer { name: string; pending?: number; idle_ms?: number; inactive_ms?: number }
/** key_info.extra.groups 的一项（docs/drivers/redis.md §8.1） */
export interface StreamGroup { name: string; consumers?: number; pending?: number; last_delivered_id?: string; entries_read?: number | null; lag?: number | null; consumer_list?: StreamConsumer[] }

// ---------- 显示 ----------

/** 秒数写成 1d 2h 3m 4s 这样的短格式。 */
export function shortDuration(sec: number): string {
  if (!Number.isFinite(sec) || sec < 0) return ''
  if (sec < 60) return `${sec}s`
  const d = Math.floor(sec / 86400)
  const h = Math.floor((sec % 86400) / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = Math.floor(sec % 60)
  const parts: string[] = []
  if (d) parts.push(`${d}d`)
  if (h) parts.push(`${h}h`)
  if (m && !d) parts.push(`${m}m`)
  if (s && !d && !h) parts.push(`${s}s`)
  return parts.join(' ')
}
