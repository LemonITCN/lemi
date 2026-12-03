// JSON 树编辑的纯逻辑（ReJSON 键视图用）：按路径读写、改键名、删除、追加、换类型、展平成可见行。不依赖 Vue。

export type JPath = (string | number)[]
export type JKind = 'object' | 'array' | 'string' | 'number' | 'boolean' | 'null'

export function kindOf(v: unknown): JKind {
  if (v === null || v === undefined) return 'null'
  if (Array.isArray(v)) return 'array'
  if (typeof v === 'object') return 'object'
  if (typeof v === 'number') return 'number'
  if (typeof v === 'boolean') return 'boolean'
  return 'string'
}

export function clone<T>(v: T): T { return v === undefined ? v : JSON.parse(JSON.stringify(v)) }

export function getAt(doc: unknown, path: JPath): unknown {
  let cur: any = doc
  for (const p of path) {
    if (cur === null || typeof cur !== 'object') return undefined
    cur = cur[p as any]
  }
  return cur
}

/** 在副本上按路径设置值，返回新文档（根路径直接替换）。 */
export function setAt(doc: unknown, path: JPath, value: unknown): unknown {
  if (!path.length) return value
  const out = clone(doc) as any
  const parent = getAt(out, path.slice(0, -1)) as any
  if (parent === null || typeof parent !== 'object') return out
  parent[path[path.length - 1] as any] = value
  return out
}

/** 删除对象的字段或数组的元素。 */
export function removeAt(doc: unknown, path: JPath): unknown {
  if (!path.length) return null
  const out = clone(doc) as any
  const parent = getAt(out, path.slice(0, -1)) as any
  const last = path[path.length - 1]
  if (Array.isArray(parent)) parent.splice(Number(last), 1)
  else if (parent && typeof parent === 'object') delete parent[last as string]
  return out
}

/** 改对象字段的名字（保持字段顺序）；新名字已存在时返回 null。 */
export function renameAt(doc: unknown, path: JPath, name: string): unknown | null {
  const parent = getAt(doc, path.slice(0, -1))
  const old = path[path.length - 1]
  if (!parent || typeof parent !== 'object' || Array.isArray(parent)) return null
  if (name === old) return doc
  if (Object.prototype.hasOwnProperty.call(parent, name)) return null
  const next: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(parent as Record<string, unknown>)) next[k === old ? name : k] = v
  return setAt(doc, path.slice(0, -1), next)
}

/** 往对象里加字段（名字自动避开已有的）或往数组末尾加元素，返回新文档与新节点的路径。 */
export function appendAt(doc: unknown, path: JPath, base = 'field'): { doc: unknown; path: JPath } {
  const target = getAt(doc, path)
  if (Array.isArray(target)) {
    const next = [...target, null]
    return { doc: setAt(doc, path, next), path: [...path, next.length - 1] }
  }
  if (target && typeof target === 'object') {
    let name = base
    for (let i = 2; Object.prototype.hasOwnProperty.call(target, name); i++) name = base + i
    return { doc: setAt(doc, path, { ...(target as object), [name]: null }), path: [...path, name] }
  }
  return { doc, path }
}

/** 换类型时的默认值（能保留的尽量保留：数字 ↔ 字符串）。 */
export function convert(v: unknown, kind: JKind): unknown {
  switch (kind) {
    case 'object': return kindOf(v) === 'object' ? v : {}
    case 'array': return Array.isArray(v) ? v : []
    case 'string': return v === null || typeof v === 'object' ? '' : String(v)
    case 'number': { const n = Number(v); return typeof v !== 'object' && Number.isFinite(n) ? n : 0 }
    case 'boolean': return v === true || v === 'true'
  }
  return null
}

/** 可见的一行。 */
export interface JRow { id: string; path: JPath; depth: number; key: string | number | null; kind: JKind; value: unknown; size: number; open: boolean }

export const pathId = (p: JPath) => JSON.stringify(p)

/** 按展开状态把文档展平成行（根是第一行）；expanded 里记的是与默认（depth < 2 展开）相反的路径。 */
export function flatten(doc: unknown, toggled: Set<string>, max = 5000): JRow[] {
  const out: JRow[] = []
  const walk = (v: unknown, path: JPath, depth: number, key: string | number | null) => {
    if (out.length >= max) return
    const kind = kindOf(v)
    const id = pathId(path)
    const container = kind === 'object' || kind === 'array'
    const size = kind === 'array' ? (v as unknown[]).length : kind === 'object' ? Object.keys(v as object).length : 0
    const def = depth < 2
    const open = container && (toggled.has(id) ? !def : def)
    out.push({ id, path, depth, key, kind, value: v, size, open })
    if (!open) return
    if (kind === 'array') (v as unknown[]).forEach((x, i) => walk(x, [...path, i], depth + 1, i))
    else for (const [k, x] of Object.entries(v as Record<string, unknown>)) walk(x, [...path, k], depth + 1, k)
  }
  walk(doc, [], 0, null)
  return out
}

/** 标量的编辑文本。 */
export function scalarText(v: unknown): string {
  if (v === null || v === undefined) return 'null'
  if (typeof v === 'string') return v
  return String(v)
}

/** 编辑框文本 → 值（按原来的类型）；数字不合法返回 undefined。 */
export function parseScalar(kind: JKind, text: string): unknown {
  switch (kind) {
    case 'number': { const t = text.trim(); const n = Number(t); return t !== '' && Number.isFinite(n) ? n : undefined }
    case 'boolean': return text === 'true'
    case 'null': return null
  }
  return text
}
