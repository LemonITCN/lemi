// 结构页与对话框用的纯函数：索引名校验、JSON 对象解析、设置展开与可改判断、追加字段的映射、映射树。

/** 索引名（ES 规则的常见部分）：小写；不含 \ / * ? " < > | 空白 , # :；不以 - _ + 开头；不是 . 或 ..；不超过 255 字节。 */
export function indexNameOK(n: string): boolean {
  if (!n || n === '.' || n === '..' || /^[-_+]/.test(n)) return false
  if (n !== n.toLowerCase() || /[\\/*?"<>|\s,#:]/.test(n)) return false
  return new TextEncoder().encode(n).length <= 255
}

/** 逗号或空白分隔的名称。 */
export function splitNames(s: string): string[] {
  return s.split(/[,\s]+/).map((x) => x.trim()).filter(Boolean)
}

/** 解析 JSON 对象：空文本且 allowEmpty 时返回 null；不是对象或不合法时返回 undefined。 */
export function parseObject(text: string, allowEmpty = false): Record<string, unknown> | null | undefined {
  const s = text.trim()
  if (!s) return allowEmpty ? null : undefined
  try {
    const v = JSON.parse(s)
    return v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : undefined
  } catch {
    return undefined
  }
}

/** 设置展开成「点号路径 → 文本」（嵌套与扁平两种写法都接受；数组与对象值写成 JSON）。 */
export function flattenSettings(v: unknown, prefix = '', out: Record<string, string> = {}): Record<string, string> {
  if (!v || typeof v !== 'object' || Array.isArray(v)) {
    if (prefix) out[prefix] = typeof v === 'string' ? v : JSON.stringify(v)
    return out
  }
  for (const [k, x] of Object.entries(v as Record<string, unknown>)) {
    const p = prefix ? prefix + '.' + k : k
    if (x && typeof x === 'object' && !Array.isArray(x)) flattenSettings(x, p, out)
    else out[p] = typeof x === 'string' ? x : JSON.stringify(x)
  }
  return out
}

/** 设置能不能在线修改：名单里的名称精确匹配，或以 * 结尾的前缀匹配。 */
export function isDynamic(key: string, list: string[]): boolean {
  return list.some((d) => (d.endsWith('*') ? key.startsWith(d.slice(0, -1)) : d === key))
}

/** 设置的新值：原值是数组（JSON）时按 JSON 解析，其余按文本。 */
export function settingValue(text: string, orig?: string): unknown {
  if (orig !== undefined && orig.startsWith('[')) {
    try { return JSON.parse(text) } catch { return text }
  }
  return text
}

export interface FieldRow { path: string; type: string; params: string }

/** 追加字段的表格行转成 {properties: …}（点号路径展开成对象的 properties）；出错时返回出错的行号（从 1 起）与原因。 */
export function buildProperties(rows: FieldRow[]): { properties: Record<string, unknown> } | { row: number; reason: 'field' | 'params' } {
  const props: Record<string, any> = {}
  let n = 0
  for (const r of rows) {
    n++
    const path = r.path.trim()
    if (!path && !r.type && !r.params.trim()) continue
    if (!path || !r.type || path.split('.').some((p) => !p)) return { row: n, reason: 'field' }
    let extra: Record<string, unknown> = {}
    if (r.params.trim()) {
      const p = parseObject(r.params)
      if (!p) return { row: n, reason: 'params' }
      extra = p
    }
    const parts = path.split('.')
    let cur = props
    for (const p of parts.slice(0, -1)) {
      cur[p] ||= { properties: {} }
      cur[p].properties ||= {}
      cur = cur[p].properties
    }
    cur[parts[parts.length - 1]] = { type: r.type, ...extra }
  }
  return { properties: props }
}

/** 映射树的一行。 */
export interface MappingNode { name: string; path: string; type: string; params: Record<string, unknown>; children: MappingNode[]; multi?: boolean }

/** 映射（{properties: …}，或包在 mappings 里）转成树：对象 / nested 的 properties 为子节点，多字段（fields）也作为子节点。 */
export function mappingTree(mapping: unknown): MappingNode[] {
  let m = mapping as Record<string, any> | null
  if (m && typeof m === 'object' && m.mappings && typeof m.mappings === 'object') m = m.mappings
  const walk = (props: Record<string, any>, prefix: string): MappingNode[] =>
    Object.keys(props || {}).sort().map((name) => {
      const def = props[name] || {}
      const path = prefix ? prefix + '.' + name : name
      const { type, properties, fields, ...params } = def
      const children = properties ? walk(properties, path) : []
      const multi = fields ? Object.keys(fields).sort().map((f) => {
        const { type: ft, ...fp } = fields[f] || {}
        return { name: f, path: path + '.' + f, type: ft || '', params: fp, children: [], multi: true }
      }) : []
      return { name, path, type: type || (properties ? 'object' : ''), params, children: [...children, ...multi] }
    })
  return m && typeof m === 'object' && m.properties ? walk(m.properties, '') : []
}

/** 树里的字段总数。 */
export function countFields(nodes: MappingNode[]): number {
  return nodes.reduce((n, x) => n + 1 + countFields(x.children), 0)
}

/** 映射里除 properties 以外的顶层参数（dynamic、_source、_routing…）。 */
export function mappingMeta(mapping: unknown): Record<string, unknown> {
  let m = mapping as Record<string, any> | null
  if (m && typeof m === 'object' && m.mappings && typeof m.mappings === 'object') m = m.mappings
  if (!m || typeof m !== 'object') return {}
  const rest: Record<string, unknown> = { ...m }
  delete rest.properties
  return rest
}

/** 模板名的前缀 → 模板类型。 */
export const TEMPLATE_PREFIX: Record<string, string> = { _index_template: 'index_template', _component_template: 'component_template', _template: 'legacy_template' }

/** 结构页的对象名是不是模板（_index_template/<名> 等），是时返回类型与名称。 */
export function templateRef(table: string): { kind: string; name: string } | null {
  const i = table.indexOf('/')
  if (i <= 0) return null
  const kind = TEMPLATE_PREFIX[table.slice(0, i)]
  return kind ? { kind, name: table.slice(i + 1) } : null
}
