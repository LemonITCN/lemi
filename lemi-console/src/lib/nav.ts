// 通用对象树（docs/drivers.md §3，GET /connections/{cid}/nav）：节点类型与纯函数——可见行展开、名称过滤、
// 动作词表分组、管理动作的参数、图标与分组名。对象树面板与 vitest 共用，不依赖 Vue。
import { icons } from '@/components/icons/icons'

export interface NavRef { catalog?: string; db?: string; table?: string; type?: string }

export interface NavNode {
  /** 在本连接内唯一（记住展开状态用） */
  key: string
  /** 再请求下一层时原样传回 */
  path: string[]
  kind: string
  name: string
  /** 分组文件夹的类别（tables、views、collections…），按它取本地化名称 */
  group?: string
  icon: string
  expandable: boolean
  /** 灰色附注 */
  detail?: string
  /** 右侧小标 */
  badge?: string
  comment?: string
  /** 双击的默认动作 */
  open?: string
  actions: string[]
  ref: NavRef
  /** 系统库 / 系统对象（淡色） */
  system?: boolean
  size_bytes?: number
  /** 文件夹下的对象数 */
  count?: number
  /** 已经取到的下一层：直接显示，不再请求 */
  children?: NavNode[]
}

/**
 * 一层节点（next 非空表示还有下一页）。filter 是取这一层时传给服务端的名称过滤（非关系库，例如 Redis 的键模式）：
 * 与当前过滤框的内容相同时，这一层已经由服务端过滤过，本地不再按名称过滤。
 */
export interface NavLevel { nodes: NavNode[]; next: string; filter?: string }

/** 文件夹节点的对象数：count，或者没扫完时 detail 里的「37+」。 */
function folderCount(n: NavNode): number | undefined {
  if (typeof n.count === 'number') return n.count
  const m = /^(\d[\d,]*)\+?$/.exec((n.detail || '').trim())
  return m ? Number(m[1].replace(/,/g, '')) : undefined
}

/**
 * 「加载更多」时把下一页并进这一层：同一个键的节点只留一个。分页扫描的文件夹（Redis 键前缀）会在后面的页里再次出现，
 * 它的对象数按各页累加：还有下一页时写成「N+」，扫描完毕后为准确的 count。
 */
export function mergeNodes(cur: NavNode[], next: NavNode[], more: boolean): NavNode[] {
  const idx = new Map(cur.map((n, i) => [n.key, i]))
  const out = [...cur]
  for (const n of next) {
    const i = idx.get(n.key)
    if (i === undefined) {
      idx.set(n.key, out.length)
      out.push(n)
      continue
    }
    const old = out[i]
    if (old.kind !== 'folder' || n.kind !== 'folder') continue
    const a = folderCount(old)
    const b = folderCount(n)
    if (a === undefined || b === undefined) continue
    const sum = a + b
    out[i] = more ? { ...old, count: undefined, detail: `${sum}+` } : { ...old, count: sum, detail: '' }
  }
  return out
}

/** 这一层是否已经按 q（过滤框的原文）在服务端过滤过。 */
export function filteredBy(lv: NavLevel, q: string | undefined): boolean {
  const s = (q || '').trim()
  return !!s && lv.filter === s
}

/** 一层的定位：展开节点时传回它的 path 与 ref.catalog。 */
export interface LevelRef { path: string[]; catalog: string }

export const ROOT_LEVEL: LevelRef = { path: [], catalog: '' }

export function levelKey(connId: string, l: LevelRef): string {
  return connId + '\u0000' + (l.catalog || '') + '\u0000' + JSON.stringify(l.path)
}

/** 展开节点得到的那一层。 */
export function childLevel(n: NavNode): LevelRef {
  return { path: n.path || [], catalog: n.ref?.catalog || '' }
}

/** GET /nav 的查询串。 */
export function navQuery(l: LevelRef, opts: { cursor?: string; filter?: string; limit?: number } = {}): string {
  const q = new URLSearchParams()
  if (l.path.length) q.set('path', JSON.stringify(l.path))
  if (l.catalog) q.set('catalog', l.catalog)
  if (opts.cursor) q.set('cursor', opts.cursor)
  if (opts.filter) q.set('filter', opts.filter)
  if (opts.limit) q.set('limit', String(opts.limit))
  const s = q.toString()
  return s ? '?' + s : ''
}

/** 容器节点（catalog、库、分组文件夹）：名称过滤不作用在它们上面。 */
export const CONTAINER_KINDS = new Set(['catalog', 'database', 'folder'])
export function isContainer(n: NavNode): boolean { return CONTAINER_KINDS.has(n.kind) }

/** 默认展开：带着下一层的分组文件夹（关系库的表、视图…分组）。其余节点默认收起。 */
export function defaultExpanded(n: NavNode): boolean { return n.kind === 'folder' && Array.isArray(n.children) }

export function nameMatches(n: NavNode, q: string): boolean {
  const s = q.trim().toLowerCase()
  return !s || n.name.toLowerCase().includes(s)
}

/** 已加载的若干层里是否有名称匹配的对象（筛选时决定连接是否显示）；服务端按这个条件过滤过的层有节点就算匹配。 */
export function anyMatch(levels: NavLevel[], q: string): boolean {
  const s = q.trim().toLowerCase()
  if (!s) return true
  const hit = (list: NavNode[]): boolean => list.some((n) => (!isContainer(n) && n.name.toLowerCase().includes(s)) || (!!n.children && hit(n.children)))
  return levels.some((l) => (filteredBy(l, q) && l.nodes.length > 0) || hit(l.nodes))
}

/** 树上的一行。node：节点；more：这一层还有下一页（「加载更多」）。 */
export interface TreeRow {
  id: string
  type: 'node' | 'more'
  /** 0 = 连接下的第一层 */
  depth: number
  node?: NavNode
  /** node 行：节点所在的层；more 行：要续取的层 */
  level: LevelRef
}

export interface RowsInput {
  /** 取一层（没加载过返回 undefined） */
  get: (l: LevelRef) => NavLevel | undefined
  expanded: (n: NavNode) => boolean
  /** 名称过滤（只作用在对象上，不作用在库与分组上） */
  filter?: string
  /** 关系库连接设置了默认库时，根层只显示这个库 */
  onlyDatabase?: string
}

/** 按展开状态把一个连接的树展平成可见行。 */
export function visibleRows(root: LevelRef, inp: RowsInput): TreeRow[] {
  const out: TreeRow[] = []
  const q = (inp.filter || '').trim().toLowerCase()
  const walk = (l: LevelRef, lv: NavLevel, depth: number) => {
    const lk = levelKey('', l)
    // 服务端已经按当前过滤条件过滤过的层（非关系库的键模式等）不再按名称本地过滤
    const local = q && !filteredBy(lv, inp.filter)
    for (const n of lv.nodes) {
      if (depth === 0 && inp.onlyDatabase && n.kind === 'database' && n.name !== inp.onlyDatabase) continue
      if (local && !isContainer(n) && !n.name.toLowerCase().includes(q)) continue
      out.push({ id: lk + '|' + n.key, type: 'node', depth, node: n, level: l })
      if (!n.expandable || !inp.expanded(n)) continue
      const cl = childLevel(n)
      if (Array.isArray(n.children)) walk(cl, { nodes: n.children, next: '' }, depth + 1)
      else {
        const sub = inp.get(cl)
        if (sub) walk(cl, sub, depth + 1)
      }
    }
    if (lv.next) out.push({ id: lk + '|more', type: 'more', depth, level: l })
  }
  const rl = inp.get(root)
  if (rl) walk(root, rl, 0)
  return out
}

/** 展开了、但下一层还没加载的节点（刷新连接后自动补取）。 */
export function pendingLevels(rows: TreeRow[], inp: RowsInput): NavNode[] {
  return rows.filter((r) => r.type === 'node' && r.node!.expandable && !Array.isArray(r.node!.children) && inp.expanded(r.node!) && !inp.get(childLevel(r.node!))).map((r) => r.node!)
}

// ---------- 图标与分组名 ----------

const KIND_ICONS: Record<string, string> = {
  catalog: 'catalog', database: 'database', folder: 'folder', table: 'table', view: 'view', matview: 'matview', partition: 'partition',
  procedure: 'procedure', function: 'function', trigger: 'trigger', event: 'event', sequence: 'sequence', type: 'datatype', extension: 'extension',
  collection: 'collection', gridfs: 'gridfs', index: 'index', datastream: 'datastream', alias: 'link', template: 'template', key: 'key',
  column: 'column', user: 'user', role: 'shield',
}

/** 节点图标：服务端给的图标名在图标集里就用它，否则按节点类型取。 */
export function nodeIcon(n: NavNode): string {
  if (n.icon && icons[n.icon]) return n.icon
  return KIND_ICONS[n.kind] || 'page-empty'
}

/** 关系库旧对象树就有的分组（词条在 explorer.<分组> 下）。 */
const LEGACY_GROUPS = new Set(['tables', 'views', 'procedures', 'functions', 'triggers', 'events'])

/** 分组文件夹名称的词条键；没有 group 时返回空串（显示 name）。 */
export function groupKey(n: NavNode): string {
  if (n.kind !== 'folder' || !n.group) return ''
  return LEGACY_GROUPS.has(n.group) ? 'explorer.' + n.group : 'explorer.group.' + n.group
}

// ---------- 动作词表 ----------

/** 右键菜单的分组与顺序（组间加分隔线）；不在这里的词（关系库专用的 erd、dump、run_sql_file）忽略。
 *  ddl 只出现在 PostgreSQL 另有的对象（物化视图、分区、序列、类型、扩展）上，关系库旧有的对象菜单由各模块登记。 */
export const ACTION_GROUPS: string[][] = [
  ['data', 'console', 'ddl'],
  ['design', 'indexes', 'mapping', 'settings', 'stats'],
  ['export', 'import'],
  ['new_table', 'new_collection', 'new_key', 'new_index', 'create_database'],
  ['rename', 'ttl'],
  ['monitor', 'users', 'backup'],
  ['copy_name', 'refresh'],
  ['truncate', 'delete_keys', 'flush', 'drop', 'drop_database'],
]

/** 危险动作：要输入对象名二次确认。 */
export const DANGER_ACTIONS = new Set(['drop', 'truncate', 'flush', 'delete_keys', 'drop_database'])

/** 走 POST /connections/{cid}/actions（先预览、后执行）的管理动作。 */
export const ADMIN_ACTIONS = new Set(['new_table', 'new_collection', 'new_key', 'new_index', 'create_database', 'rename', 'ttl', 'truncate', 'delete_keys', 'flush', 'drop', 'drop_database'])

/** 查看结构的动作（打开只读的结构标签，section 为定位到的分区）。 */
export const STRUCTURE_ACTIONS: Record<string, string> = { design: 'fields', indexes: 'indexes', mapping: 'mapping', settings: 'settings', stats: 'stats' }

/** 要写权限的动作（只读连接、只读成员看不到）。 */
export function needsWrite(a: string): boolean { return ADMIN_ACTIONS.has(a) || a === 'import' }

/** 节点右键菜单的动作分组：只留认识的词并按分组排好；没有写权限时去掉写操作，不是连接管理者时去掉账号。 */
export function menuGroups(n: NavNode, opts: { canWrite: boolean; canManage: boolean }): string[][] {
  const have = new Set(n.actions || [])
  const out: string[][] = []
  for (const g of ACTION_GROUPS) {
    const list = g.filter((a) => have.has(a) && (opts.canWrite || !needsWrite(a)) && (opts.canManage || a !== 'users'))
    if (list.length) out.push(list)
  }
  return out
}

/** 复制名称：对象用完整名（ref.table，Redis 键为完整键名），库与文件夹用显示名。 */
export function copyNameOf(n: NavNode): string { return n.ref?.table || n.name }

/** 危险动作要用户输入的确认文字。 */
export function confirmNameOf(n: NavNode): string { return n.name }

export interface ActionField {
  key: string
  type: 'text' | 'number' | 'select' | 'json' | 'textarea'
  required?: boolean
  options?: string[]
  value?: string
  placeholder?: string
  /** json 字段：校验是合法 JSON 后按原文传（字段顺序有意义时，例如 MongoDB 的复合索引键） */
  raw?: boolean
  /** 标签的词条键（没有时用 explorer.actField.<key>） */
  label?: string
}

/**
 * 管理动作的参数（POST /actions 的 params）。约定的参数名：
 *   rename → new_name；new_table / new_collection / create_database → name；new_index → name + body（JSON，索引键或映射，由驱动解释）；
 *   new_key → name + type + value + ttl（秒）；ttl → ttl（秒，-1 = 永不过期）；delete_keys → pattern（留空 = 节点自己的前缀）。
 */
export function actionFields(action: string, n: NavNode): ActionField[] {
  switch (action) {
    case 'rename': return [{ key: 'new_name', type: 'text', required: true, value: n.ref?.table || n.name }]
    case 'new_table': case 'new_collection': case 'create_database': return [{ key: 'name', type: 'text', required: true }]
    case 'new_index': return [{ key: 'name', type: 'text', required: true }, { key: 'body', type: 'json', placeholder: '{"age": 1}' }]
    case 'new_key': return [
      { key: 'name', type: 'text', required: true },
      { key: 'type', type: 'select', options: ['string', 'hash', 'list', 'set', 'zset', 'stream'], value: 'string' },
      { key: 'value', type: 'textarea' },
      { key: 'ttl', type: 'number', placeholder: '-1' },
    ]
    case 'ttl': return [{ key: 'ttl', type: 'number', required: true, placeholder: '-1' }]
    case 'delete_keys': return [{ key: 'pattern', type: 'text', placeholder: 'user:*' }]
  }
  return []
}

/** 把表单值转成 params：数字字段转数字，JSON 字段解析（解析失败抛错，message 为字段键），空的可选字段不传。 */
export function actionParams(fields: ActionField[], values: Record<string, string>): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const f of fields) {
    const raw = (values[f.key] ?? '').trim()
    if (!raw) {
      if (f.required) throw new Error(f.key)
      continue
    }
    if (f.type === 'number') {
      const n = Number(raw)
      if (!Number.isFinite(n)) throw new Error(f.key)
      out[f.key] = n
    } else if (f.type === 'json') {
      let v: unknown
      try { v = JSON.parse(raw) } catch { throw new Error(f.key) }
      out[f.key] = f.raw ? raw : v
    } else {
      out[f.key] = f.type === 'textarea' ? values[f.key] : raw
    }
  }
  return out
}
