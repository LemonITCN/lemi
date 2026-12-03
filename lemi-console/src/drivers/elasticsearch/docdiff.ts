// 整篇文档编辑器的修改计算：与原文按顶层字段比较，生成 /data/apply 的 update（set + old，单元格编码）。
// 字符串原样，null 为 null，其余（数字、布尔、对象、数组）为 {"$json": 值}；删掉的字段在 set 里为 {"$none": true}，
// 新加的字段在 old 里为 {"$none": true}（服务端按 old 比较当前值做乐观并发）。

/** 普通 JSON 值 → 单元格编码。 */
export function cellOf(v: unknown): unknown {
  if (v === null || v === undefined) return null
  if (typeof v === 'string') return v
  return { $json: v }
}

/** 两个 JSON 值是否相同（对象不看键的顺序）。 */
export function sameJSON(a: unknown, b: unknown): boolean {
  if (a === b) return true
  if (typeof a !== typeof b || a === null || b === null || typeof a !== 'object') return false
  if (Array.isArray(a) !== Array.isArray(b)) return false
  if (Array.isArray(a)) {
    const bb = b as unknown[]
    return a.length === bb.length && a.every((x, i) => sameJSON(x, bb[i]))
  }
  const ao = a as Record<string, unknown>
  const bo = b as Record<string, unknown>
  const ak = Object.keys(ao)
  if (ak.length !== Object.keys(bo).length) return false
  return ak.every((k) => k in bo && sameJSON(ao[k], bo[k]))
}

/** 原文与编辑后的文档的差异；没有变化返回 null。 */
export function docChanges(orig: Record<string, unknown>, next: Record<string, unknown>): { set: Record<string, unknown>; old: Record<string, unknown> } | null {
  const set: Record<string, unknown> = {}
  const old: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(next)) {
    if (k in orig && sameJSON(orig[k], v)) continue
    set[k] = cellOf(v)
    old[k] = k in orig ? cellOf(orig[k]) : { $none: true }
  }
  for (const k of Object.keys(orig)) {
    if (k in next) continue
    set[k] = { $none: true }
    old[k] = cellOf(orig[k])
  }
  return Object.keys(set).length ? { set, old } : null
}
