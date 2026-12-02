// 表格的纯逻辑：单元格文本、TSV 解析与生成、复制格式、改动集合 → 变更集请求、筛选条件。不依赖 Vue，vitest 直接测。
// 非关系库的单元格扩展编码（$json、$ext、$none）见 lib/cells.ts；docMode 表示文档类结果（非关系库：字段可以缺失、键不能改）。
import type { Cell, ResultColumn } from '@/lib/meta'
import { quoteIdent, quoteString, hexLiteral, isNumericText, type Dialect } from '@/lib/sql'
import { compactJSON, extText, isExtCell, isJsonCell, isNoneCell, isNumericCell, plainJSON } from '@/lib/cells'

export const NUMERIC_KINDS = new Set(['int', 'decimal', 'float', 'bit', 'year', 'bool'])

export function isBin(v: any): v is { $bin: string; len: number } { return !!v && typeof v === 'object' && '$bin' in v }
export function isTrunc(v: any): v is { $trunc: string; len: number } { return !!v && typeof v === 'object' && '$trunc' in v }
export function isDefault(v: any): v is { $default: true } { return !!v && typeof v === 'object' && '$default' in v }
export function isHex(v: any): v is { $hex: string } { return !!v && typeof v === 'object' && '$hex' in v }

export function b64ToBytes(b64: string): Uint8Array {
  const s = atob(b64)
  const out = new Uint8Array(s.length)
  for (let i = 0; i < s.length; i++) out[i] = s.charCodeAt(i)
  return out
}

export function bytesToHex(b: Uint8Array, max = Infinity): string {
  let s = ''
  const n = Math.min(b.length, max)
  for (let i = 0; i < n; i++) s += b[i].toString(16).padStart(2, '0')
  return s
}

export function hexToB64(hex: string): string {
  const h = hex.replace(/^0x/i, '').replace(/\s+/g, '')
  let s = ''
  for (let i = 0; i + 1 < h.length; i += 2) s += String.fromCharCode(parseInt(h.slice(i, i + 2), 16))
  return btoa(s)
}

/** 表格里显示的文本（单行）。 */
export function displayText(v: Cell | undefined): string {
  if (v === null || v === undefined) return 'NULL'
  if (typeof v === 'string') {
    const s = v.length > 300 ? v.slice(0, 300) : v
    return s.replace(/\r?\n/g, ' ↵ ').replace(/\t/g, ' ')
  }
  if (isBin(v)) {
    const b = b64ToBytes(v.$bin)
    return '0x' + bytesToHex(b, 16).toUpperCase() + (v.len > 16 ? '…' : '') + (v.len > 16 ? ` (${v.len} B)` : '')
  }
  if (isTrunc(v)) return v.$trunc.slice(0, 300).replace(/\r?\n/g, ' ↵ ') + '…'
  if (isDefault(v)) return 'DEFAULT'
  if (isHex(v)) return '0x' + v.$hex.replace(/^0x/i, '').toUpperCase()
  if (isJsonCell(v)) return compactJSON(v.$json, 300)
  if (isExtCell(v)) return extText(v.$ext, v.v)
  if (isNoneCell(v)) return ''
  return String(v)
}

/** 复制用的纯文本（NULL 为空串，二进制为 0x 十六进制）。 */
export function plainText(v: Cell | undefined, nullText = ''): string {
  if (v === null || v === undefined) return nullText
  if (typeof v === 'string') return v
  if (isBin(v)) return '0x' + bytesToHex(b64ToBytes(v.$bin)).toUpperCase()
  if (isTrunc(v)) return v.$trunc
  if (isDefault(v)) return ''
  if (isHex(v)) return '0x' + v.$hex.replace(/^0x/i, '').toUpperCase()
  if (isJsonCell(v)) return compactJSON(v.$json)
  if (isExtCell(v)) return extText(v.$ext, v.v)
  if (isNoneCell(v)) return ''
  return String(v)
}

/** 单元格的显示类别：null（NULL）、none（文档没有这个字段，淡色的空）、num（数值，右对齐）、special（二进制、截断、特殊类型等，着色）。 */
export function cellKind(v: Cell | undefined): '' | 'null' | 'none' | 'num' | 'special' {
  if (v === null || v === undefined) return 'null'
  if (typeof v !== 'object') return ''
  if (isNoneCell(v)) return 'none'
  if (isNumericCell(v)) return 'num'
  return 'special'
}

export function sameCell(a: Cell | undefined, b: Cell | undefined): boolean {
  if (a === b) return true
  if (a === null || b === null || a === undefined || b === undefined) return false
  return JSON.stringify(a) === JSON.stringify(b)
}

// ---------- TSV ----------

/** 生成与 Excel 兼容的 TSV：含制表符、换行、引号的字段用双引号包住并双写引号。 */
export function toTSV(rows: string[][]): string {
  return rows.map((r) => r.map((f) => (/[\t\n\r"]/.test(f) ? '"' + f.replace(/"/g, '""') + '"' : f)).join('\t')).join('\n')
}

/** 解析从 Excel / 表格复制来的 TSV（支持引号包住的多行单元格）。 */
export function parseTSV(text: string): string[][] {
  const rows: string[][] = []
  let row: string[] = []
  let field = ''
  let i = 0
  let quoted = false
  let atStart = true
  text = text.replace(/\r\n?/g, '\n')
  while (i < text.length) {
    const ch = text[i]
    if (quoted) {
      if (ch === '"') {
        if (text[i + 1] === '"') { field += '"'; i += 2; continue }
        quoted = false
        i++
        continue
      }
      field += ch
      i++
      continue
    }
    if (ch === '"' && atStart) { quoted = true; atStart = false; i++; continue }
    if (ch === '\t') { row.push(field); field = ''; atStart = true; i++; continue }
    if (ch === '\n') { row.push(field); rows.push(row); row = []; field = ''; atStart = true; i++; continue }
    field += ch
    atStart = false
    i++
  }
  if (field !== '' || row.length) { row.push(field); rows.push(row) }
  // Excel 复制会在最后多一个换行
  while (rows.length > 1 && rows[rows.length - 1].length === 1 && rows[rows.length - 1][0] === '') rows.pop()
  return rows
}

// ---------- 复制为 ----------

export type CopyFormat = 'tsv' | 'csv' | 'json' | 'insert' | 'update' | 'markdown' | 'where'

function csvField(s: string): string { return /[",\n\r]/.test(s) ? '"' + s.replace(/"/g, '""') + '"' : s }

function sqlLit(v: Cell | undefined, kind: string, d: Dialect): string {
  if (v === null || v === undefined) return 'NULL'
  if (isDefault(v)) return 'DEFAULT'
  if (isBin(v)) return hexLiteral(bytesToHex(b64ToBytes(v.$bin)), d)
  if (isHex(v)) return hexLiteral(v.$hex, d)
  const s = plainText(v)
  if (NUMERIC_KINDS.has(kind) && isNumericText(s)) return s
  return quoteString(s, d)
}

/**
 * 把选中的单元格转成某种格式的文本。cols 为选中的列，rows 为选中的行（每行只含这些列的值）。
 * docMode（文档类结果）时 JSON 按字段还原成文档（$json 展开、$ext 写成 Extended JSON、没有的字段省略）。
 */
export function copyAs(fmt: CopyFormat, cols: ResultColumn[], rows: (Cell | undefined)[][], opts: { dialect: Dialect; table?: string; keyCols?: string[]; keyRows?: (Cell | undefined)[][]; keyKinds?: string[]; docMode?: boolean } = { dialect: 'mysql' }): string {
  const d = opts.dialect
  const names = cols.map((c) => c.origin || c.name)
  switch (fmt) {
    case 'tsv':
      return toTSV(rows.map((r) => r.map((v) => plainText(v))))
    case 'csv':
      return [names.map(csvField).join(','), ...rows.map((r) => r.map((v) => csvField(plainText(v))).join(','))].join('\n')
    case 'json':
      if (opts.docMode) {
        return JSON.stringify(rows.map((r) => {
          const doc: Record<string, unknown> = {}
          names.forEach((n, i) => {
            const p = plainJSON(r[i] ?? null)
            if (p.ok) doc[n] = p.value
          })
          return doc
        }), null, 2)
      }
      return JSON.stringify(rows.map((r) => Object.fromEntries(names.map((n, i) => [n, r[i] === null || r[i] === undefined ? null : plainText(r[i])]))), null, 2)
    case 'markdown': {
      const esc = (s: string) => s.replace(/\|/g, '\\|').replace(/\r?\n/g, '<br>')
      return ['| ' + names.map(esc).join(' | ') + ' |', '|' + names.map(() => ' --- |').join(''), ...rows.map((r) => '| ' + r.map((v) => esc(plainText(v, 'NULL'))).join(' | ') + ' |')].join('\n')
    }
    case 'insert': {
      const t = quoteIdent(opts.table || 'table_name', d)
      const cl = names.map((n) => quoteIdent(n, d)).join(', ')
      return rows.map((r) => `INSERT INTO ${t} (${cl}) VALUES (${r.map((v, i) => sqlLit(v, cols[i].kind, d)).join(', ')});`).join('\n')
    }
    case 'update': {
      const t = quoteIdent(opts.table || 'table_name', d)
      const keys = opts.keyCols || []
      return rows.map((r, ri) => {
        const sets = r.map((v, i) => `${quoteIdent(names[i], d)} = ${sqlLit(v, cols[i].kind, d)}`).join(', ')
        const kr = opts.keyRows?.[ri] || []
        // 键值按键列的种类写字面量（数值键不加引号）；不知道种类时按字符串（加引号最安全）
        const where = keys.length ? keys.map((k, i) => `${quoteIdent(k, d)} = ${sqlLit(kr[i], opts.keyKinds?.[i] || 'string', d)}`).join(' AND ') : '/* 条件 */'
        return `UPDATE ${t} SET ${sets} WHERE ${where};`
      }).join('\n')
    }
    case 'where': {
      const parts = rows.map((r) => {
        const conds = r.map((v, i) => (v === null || v === undefined ? `${quoteIdent(names[i], d)} IS NULL` : `${quoteIdent(names[i], d)} = ${sqlLit(v, cols[i].kind, d)}`))
        return conds.length > 1 ? '(' + conds.join(' AND ') + ')' : conds[0]
      })
      return parts.join(' OR ')
    }
  }
}

/** 一个单元格作为 WHERE 条件片段（按此值筛选）。 */
export function filterFor(col: ResultColumn, v: Cell | undefined, d: Dialect): string {
  const n = quoteIdent(col.origin || col.name, d)
  if (v === null || v === undefined) return `${n} IS NULL`
  return `${n} = ${sqlLit(v, col.kind, d)}`
}

/** 文档库（document）：按此值筛选的过滤器 JSON；没有这个字段时为 {"字段": {"$exists": false}}。 */
export function docFilterFor(col: ResultColumn, v: Cell | undefined): string {
  const n = col.origin || col.name
  if (isNoneCell(v)) return JSON.stringify({ [n]: { $exists: false } })
  return JSON.stringify({ [n]: plainJSON(v ?? null).value })
}

/** query string 里有特殊含义的字符（字段名里要转义）。 */
const esSpecial = /[+\-=&|><!(){}[\]^"~*?:\\/\s]/g

/** 搜索库（search）：按此值筛选的 query string（字段:"值"）；空值为 !_exists_:字段。 */
export function searchFilterFor(col: ResultColumn, v: Cell | undefined): string {
  const n = (col.origin || col.name).replace(esSpecial, (c) => '\\' + c)
  if (v === null || v === undefined || isNoneCell(v)) return `!_exists_:${n}`
  return `${n}:"${plainText(v).replace(/["\\]/g, (c) => '\\' + c)}"`
}

function isPlainObject(x: unknown): x is Record<string, unknown> { return !!x && typeof x === 'object' && !Array.isArray(x) }

/**
 * 把「按此值筛选」得到的条件并进表格页现有的筛选条件：关系库与搜索库的 query string 用 AND 连接；
 * 文档库的过滤器字段不冲突时合并成一个对象，否则用 $and；搜索库现有条件是 Query DSL 时放进 bool.filter。现有条件不合法时用新条件代替。
 */
export function mergeFilter(model: string, where: string, cond: string): string {
  const w = where.trim()
  if (!w) return cond
  if (model === 'document') {
    try {
      const a = JSON.parse(w)
      const b = JSON.parse(cond)
      if (isPlainObject(a) && isPlainObject(b)) {
        const ops = (o: Record<string, unknown>) => Object.keys(o).some((k) => k.startsWith('$'))
        if (!ops(a) && !ops(b) && !Object.keys(b).some((k) => k in a)) return JSON.stringify({ ...a, ...b })
        return JSON.stringify({ $and: [a, b] })
      }
    } catch { /* 现有条件不是合法 JSON：用新条件代替 */ }
    return cond
  }
  if (model === 'search' && w.startsWith('{')) {
    try {
      const a = JSON.parse(w)
      const qs = { query_string: { query: cond } }
      if (isPlainObject(a) && Object.keys(a).length === 1 && isPlainObject(a.query)) return JSON.stringify({ query: { bool: { filter: [a.query, qs] } } })
      return JSON.stringify({ bool: { filter: [a, qs] } })
    } catch { return cond }
  }
  return `(${w}) AND ${cond}`
}

// ---------- 变更集 ----------

export interface ChangeReq {
  op: 'update' | 'insert' | 'delete'
  key?: Record<string, any>
  set?: Record<string, any>
  old?: Record<string, any>
  values?: Record<string, any>
}

function wire(v: Cell | undefined): any {
  if (v === undefined) return null
  if (isHex(v)) return { $hex: v.$hex }
  return v
}

/**
 * 把表格里的改动转成后端的变更集：
 * orig 原始行；edits 行号 → (列号 → 新值)；added 新行；deleted 待删除的原始行号；
 * cols 结果列（origin 为表里的列名）；key 行键列名。
 * docMode（文档类结果）：列不需要 origin / table 标注；新行里没有的字段（$none）不写；$none 作为修改值表示删掉这个字段。
 */
export function buildChanges(orig: Cell[][], edits: Map<number, Map<number, Cell>>, added: Cell[][], deleted: Set<number>, cols: ResultColumn[], key: string[], opts: { docMode?: boolean } = {}): ChangeReq[] {
  const idx: Record<string, number> = {}
  cols.forEach((c, i) => { idx[c.origin || c.name] = i })
  const keyOf = (row: Cell[]) => Object.fromEntries(key.map((k) => [k, wire(row[idx[k]])]))
  const out: ChangeReq[] = []
  for (const [r, m] of edits) {
    if (deleted.has(r) || !m.size) continue
    const set: Record<string, any> = {}
    const old: Record<string, any> = {}
    for (const [c, v] of m) {
      const col = cols[c]
      if (!opts.docMode && !col.origin && !col.table) continue
      const name = col.origin || col.name
      set[name] = wire(v)
      old[name] = orig[r][c]
    }
    if (Object.keys(set).length) out.push({ op: 'update', key: keyOf(orig[r]), set, old })
  }
  for (const row of added) {
    const values: Record<string, any> = {}
    row.forEach((v, c) => {
      if (isDefault(v) || isNoneCell(v)) return
      const col = cols[c]
      if (!col) return
      values[col.origin || col.name] = wire(v)
    })
    out.push({ op: 'insert', values })
  }
  for (const r of [...deleted].sort((a, b) => a - b)) out.push({ op: 'delete', key: keyOf(orig[r]) })
  return out
}

/** 粗略估算列宽（字符宽度：中日韩按 2 计）。 */
export function textWidth(s: string): number {
  let w = 0
  for (const ch of s) w += ch.charCodeAt(0) > 0x2e80 ? 2 : 1
  return w
}
