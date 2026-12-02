// 单元格扩展编码（docs/drivers.md §4）：在字符串、null、$bin、$trunc 之外，非关系库还有
//   {"$json": 任意 JSON}            嵌套对象 / 数组 / 非字符串标量
//   {"$ext": 类型, "v": 文本}        BSON 特殊类型（v 是 MongoDB Extended JSON v2 relaxed 的文本形式）
//   {"$none": true}                 文档没有这个字段（与 null 区分）
// 这里是判断、显示文本、复制文本、编辑校验与还原成 Extended JSON 文档的纯函数，表格、值面板、控制台的 JSON / 树视图共用。
// 规则与服务端 lemi-service/internal/driver/cell.go 的 CellText / PlainJSON / ExtJSON 一致。

export interface JsonCell { $json: unknown }
export interface ExtCell { $ext: string; v: string }
export interface NoneCell { $none: true }

/** BSON 特殊类型。 */
export const EXT_TYPES = ['ObjectId', 'Date', 'Decimal128', 'Int64', 'Int32', 'Double', 'Timestamp', 'Binary', 'UUID', 'Regex', 'MinKey', 'MaxKey', 'Code'] as const

/** 数值类特殊类型：只显示数字、右对齐。 */
export const NUMERIC_EXT = new Set(['Int32', 'Int64', 'Double', 'Decimal128'])

function isObj(v: unknown): v is Record<string, any> { return !!v && typeof v === 'object' && !Array.isArray(v) }

export function isJsonCell(v: unknown): v is JsonCell { return isObj(v) && '$json' in v }
export function isExtCell(v: unknown): v is ExtCell { return isObj(v) && typeof v.$ext === 'string' }
export function isNoneCell(v: unknown): v is NoneCell { return isObj(v) && v.$none === true }

/** 特殊类型的显示文本：类型("文本")；数值类只显示数字；MinKey / MaxKey 为 MinKey()。 */
export function extText(type: string, v: string): string {
  if (type === 'MinKey' || type === 'MaxKey') return type + '()'
  if (NUMERIC_EXT.has(type)) return v
  return `${type}(${JSON.stringify(v ?? '')})`
}

/** 紧凑 JSON；max 为最多字符数（超出加省略号）。 */
export function compactJSON(x: unknown, max = Infinity): string {
  let s: string | undefined
  try { s = JSON.stringify(x) } catch { s = undefined }
  if (s === undefined) s = String(x)
  return s.length > max ? s.slice(0, max) + '…' : s
}

/** $json 是数值（表格里右对齐）。 */
export function isNumericCell(v: unknown): boolean {
  if (isJsonCell(v)) return typeof v.$json === 'number'
  if (isExtCell(v)) return NUMERIC_EXT.has(v.$ext)
  return false
}

/** 特殊类型写成 MongoDB Extended JSON 的对象形式（导出 JSON、JSON 视图用）。 */
export function extJSON(type: string, v: string): unknown {
  switch (type) {
    case 'ObjectId': return { $oid: v }
    case 'Date': return { $date: v }
    case 'Decimal128': return { $numberDecimal: v }
    case 'Int64': return { $numberLong: v }
    case 'Int32': return { $numberInt: v }
    case 'Double': return { $numberDouble: v }
    case 'MinKey': return { $minKey: 1 }
    case 'MaxKey': return { $maxKey: 1 }
    case 'Code': return { $code: v }
    case 'UUID': return { $uuid: v }
  }
  // Timestamp、Binary、Regex 等的 v 本身就是 Extended JSON 文本
  try { return JSON.parse(v) } catch { /* 不是 JSON 时按类型名包一层 */ }
  return { ['$' + type.charAt(0).toLowerCase() + type.slice(1)]: v }
}

/**
 * 单元格还原成普通 JSON 值：$json 展开、$ext 写成 Extended JSON、$bin 写成 {"$binary": …}、截断的值取已有部分；
 * $none 返回 ok = false（文档里省略这个字段）。
 */
export function plainJSON(v: unknown): { ok: boolean; value?: unknown } {
  if (v === null || v === undefined) return { ok: true, value: null }
  if (typeof v !== 'object') return { ok: true, value: v }
  if (isNoneCell(v)) return { ok: false }
  if (isJsonCell(v)) return { ok: true, value: v.$json }
  if (isExtCell(v)) return { ok: true, value: extJSON(v.$ext, v.v) }
  const o = v as Record<string, any>
  if (typeof o.$trunc === 'string') return { ok: true, value: o.$trunc }
  if (typeof o.$bin === 'string') return { ok: true, value: { $binary: { base64: o.$bin, subType: '00' } } }
  return { ok: true, value: v }
}

/** 按列名把结果行还原成文档数组（控制台的 JSON / 树视图、复制为 JSON）。 */
export function rowsToDocs(columns: { name: string }[], rows: unknown[][]): Record<string, unknown>[] {
  return rows.map((r) => {
    const d: Record<string, unknown> = {}
    columns.forEach((c, i) => {
      const p = plainJSON(r[i])
      if (p.ok) d[c.name] = p.value
    })
    return d
  })
}

/** 整篇文档（GET /sessions/{sid}/document 的返回：顶层值按单元格编码）还原成普通 JSON。 */
export function cellsToDoc(doc: unknown): unknown {
  if (!isObj(doc) || isJsonCell(doc) || isExtCell(doc)) return plainJSON(doc).value
  const out: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(doc)) {
    const p = plainJSON(v)
    if (p.ok) out[k] = p.value
  }
  return out
}

const EXT_LABELS: Record<string, (v: any) => string> = {
  $oid: (v) => `ObjectId(${JSON.stringify(v)})`,
  $date: (v) => `Date(${JSON.stringify(v)})`,
  $numberLong: (v) => String(v),
  $numberInt: (v) => String(v),
  $numberDouble: (v) => String(v),
  $numberDecimal: (v) => String(v),
  $uuid: (v) => `UUID(${JSON.stringify(v)})`,
  $code: (v) => `Code(${JSON.stringify(v)})`,
  $minKey: () => 'MinKey()',
  $maxKey: () => 'MaxKey()',
}

/** Extended JSON 的单键对象（{"$oid": …} 等）在树视图里的简写；不是时返回 undefined。 */
export function extLabel(x: unknown): string | undefined {
  if (!isObj(x)) return undefined
  const keys = Object.keys(x)
  if (keys.length !== 1) return undefined
  const f = EXT_LABELS[keys[0]]
  const v = x[keys[0]]
  if (!f || (typeof v !== 'string' && typeof v !== 'number')) return undefined
  return f(v)
}

const isoRe = /^\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d{1,9})?)?)?(?:Z|[+-]\d{2}:?\d{2})?$/

/** ISO 8601 时间（Date 类型的编辑校验）。 */
export function isISODate(s: string): boolean {
  const t = s.trim()
  return isoRe.test(t) && !Number.isNaN(Date.parse(t.replace(' ', 'T')))
}

/** 编辑特殊类型的文本时的校验；通过返回空串，否则返回错误类别（i18n 键 grid.extErr.<类别>）。 */
export function validateExt(type: string, text: string): '' | 'date' | 'int' | 'number' | 'objectId' | 'uuid' {
  const s = text.trim()
  switch (type) {
    case 'Date': return isISODate(s) ? '' : 'date'
    case 'Int32': {
      if (!/^[+-]?\d+$/.test(s)) return 'int'
      const n = Number(s)
      return n >= -2147483648 && n <= 2147483647 ? '' : 'int'
    }
    case 'Int64': return /^[+-]?\d{1,19}$/.test(s) ? '' : 'int'
    case 'Double': return /^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?$/.test(s) || /^[+-]?(Infinity|NaN)$/.test(s) ? '' : 'number'
    case 'Decimal128': return /^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?$/.test(s) || /^[+-]?(Infinity|NaN)$/.test(s) ? '' : 'number'
    case 'ObjectId': return /^[0-9a-fA-F]{24}$/.test(s) ? '' : 'objectId'
    case 'UUID': return /^[0-9a-fA-F]{8}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{12}$/.test(s) ? '' : 'uuid'
  }
  return ''
}
