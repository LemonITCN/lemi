// 连接与结构缓存：当前工作空间的连接列表、驱动描述、对象树各层（/nav，按需加载），
// 以及关系库的库与对象列表（/databases、/objects：设计器、账号、ER 图、导出等模块在用）。
import { defineStore } from 'pinia'
import { computed, ref, watch } from 'vue'
import { api } from '@/api/client'
import { levelKey, mergeNodes, navQuery, ROOT_LEVEL, type LevelRef, type NavLevel, type NavNode } from '@/lib/nav'
import { useSession } from './session'

export interface FormField {
  key: string; label: string; label_en?: string; type: string; group?: string; required?: boolean; secret?: boolean
  default?: any; placeholder?: string; help?: string; options?: { value: string; label: string }[]; show_if?: Record<string, string[]>
}
/** 各层在界面上的叫法；catalog 非空表示有 catalog 层（PostgreSQL）。 */
export interface DriverLevels { catalog?: string; db: string; table: string }
/** 查询控制台的能力（docs/drivers.md §2）。 */
export interface ConsoleInfo { language: string; split: boolean; explain: boolean; transactions: boolean; example?: string }
export interface DriverInfo {
  id: string; name: string; category: string; query_language: string; default_port?: number; file_based?: boolean
  form: FormField[]; capabilities: string[]; network: boolean
  /** relational | document | keyvalue | search */
  model?: string
  levels?: DriverLevels
  levels_en?: DriverLevels
  console?: ConsoleInfo
  edit_key_hint?: string
  methods?: string[]
}
export interface Conn {
  id: string; workspace_id: string; name: string; driver: string; color: string; folder: string; env: '' | 'prod' | 'test' | 'dev'
  read_only: boolean; ai_level: string; ai_allow: string[]; notes: string; access: 'read' | 'write' | 'manage'
  params: Record<string, any>; network?: Record<string, Record<string, any>>; secrets_set?: string[]; created_at: number; updated_at: number
}
export interface DatabaseInfo { name: string; charset?: string; collation?: string; system?: boolean; size_bytes?: number; tables?: number }
export interface ObjectInfo { name: string; comment?: string; rows?: number; size_bytes?: number; engine?: string; table?: string; detail?: string }
export interface ObjectList {
  tables: ObjectInfo[]; views: ObjectInfo[]; procedures: ObjectInfo[]; functions: ObjectInfo[]; triggers: ObjectInfo[]; events: ObjectInfo[]
  /** PostgreSQL 另有的分组 */
  matviews?: ObjectInfo[]; sequences?: ObjectInfo[]; types?: ObjectInfo[]; extensions?: ObjectInfo[]
}

export const useConns = defineStore('conns', () => {
  const session = useSession()
  const list = ref<Conn[]>([])
  const folders = ref<string[]>([])
  const drivers = ref<DriverInfo[]>([])
  const loading = ref(false)
  const dbs = ref<Record<string, DatabaseInfo[]>>({})
  const objects = ref<Record<string, ObjectList>>({})
  /** 对象树各层：levelKey(连接, {path, catalog}) → 节点 */
  const nav = ref<Record<string, NavLevel>>({})
  const health = ref<Record<string, { status: string; latency_ms?: number; error?: string }>>({})

  const byId = computed(() => Object.fromEntries(list.value.map((c) => [c.id, c])))

  async function loadDrivers() {
    if (drivers.value.length) return
    drivers.value = (await api.get('/drivers')).drivers
  }

  function driver(id: string) { return drivers.value.find((d) => d.id === id) }

  async function load() {
    if (!session.current) return
    loading.value = true
    try {
      await loadDrivers()
      const r = await api.get(`/workspaces/${session.current.id}/connections`)
      list.value = r.connections
      folders.value = r.folders || []
    } finally {
      loading.value = false
    }
  }

  /** 关系库的库列表（PostgreSQL 是某个 catalog 里的模式；catalog 为空表示连接设置里的默认数据库）。 */
  async function loadDatabases(connId: string, force = false, catalog = '') {
    const k = catalog ? connId + '\u0000' + catalog : connId
    if (dbs.value[k] && !force) return dbs.value[k]
    const r = await api.get(`/connections/${connId}/databases${catalog ? '?catalog=' + encodeURIComponent(catalog) : ''}`)
    dbs.value[k] = r.databases
    // 其他模块改了库（运行 SQL 文件等）时强制刷新：对象树的根层也跟着刷新
    const l = { path: [], catalog }
    if (force && nav.value[levelKey(connId, l)]) refreshNav(connId, l).catch(() => {})
    return r.databases as DatabaseInfo[]
  }

  /** 关系库一个库里的对象；catalog 只有 PostgreSQL 用（缓存键带上它）。 */
  async function loadObjects(connId: string, db: string, force = false, opts: { nav?: boolean; catalog?: string } = {}) {
    const cat = opts.catalog || ''
    const k = connId + '\u0000' + db + (cat ? '\u0000' + cat : '')
    if (objects.value[k] && !force) return objects.value[k]
    const r = await api.get(`/connections/${connId}/databases/${encodeURIComponent(db)}/objects${cat ? '?catalog=' + encodeURIComponent(cat) : ''}`)
    objects.value[k] = r
    // 建表、删表、导入后强制刷新：对象树里这个库的下一层也跟着刷新
    const l = { path: [db], catalog: cat }
    if (force && opts.nav !== false && nav.value[levelKey(connId, l)]) refreshNav(connId, l).catch(() => {})
    return r as ObjectList
  }

  /** loadObjects 缓存里的对象列表（没取过时为空）。 */
  function objectsOf(connId: string, db: string, catalog = ''): ObjectList | undefined {
    return objects.value[connId + '\u0000' + db + (catalog ? '\u0000' + catalog : '')]
  }

  // ---------- 对象树（/nav） ----------

  /** 正在取的层：同一层、同一过滤条件的请求合并 */
  const navInflight = new Map<string, { p: Promise<NavLevel>; f: string }>()

  async function fetchNav(connId: string, l: LevelRef, cursor = '', filter = ''): Promise<{ nodes: NavNode[]; next_cursor: string }> {
    const r = await api.get(`/connections/${connId}/nav${navQuery(l, { cursor, filter })}`)
    return { nodes: r.nodes || [], next_cursor: r.next_cursor || '' }
  }

  /**
   * 取对象树的一层（已有时直接返回，force 时重新取第一页）。filter 是传给服务端的名称过滤（非关系库的已展开层用它，
   * 见 ExplorerPanel）；不传时 force 重新取沿用这一层原来的过滤条件。
   */
  async function loadNav(connId: string, l: LevelRef = ROOT_LEVEL, force = false, filter?: string): Promise<NavLevel> {
    const k = levelKey(connId, l)
    const cur = nav.value[k]
    const f = (filter ?? cur?.filter ?? '').trim()
    if (cur && !force && (cur.filter || '') === f) return cur
    const busy = navInflight.get(k)
    if (busy && !force && busy.f === f) return busy.p
    const p: Promise<NavLevel> = fetchNav(connId, l, '', f).then((r) => {
      const lv: NavLevel = { nodes: r.nodes, next: r.next_cursor }
      if (f) lv.filter = f
      // 期间又按别的过滤条件（或强制刷新）取了这一层：以后发的为准
      if (navInflight.get(k)?.p === p) nav.value[k] = lv
      return lv
    })
    navInflight.set(k, { p, f })
    try {
      return await p
    } finally {
      if (navInflight.get(k)?.p === p) navInflight.delete(k)
    }
  }

  /** 重新取一层的第一页（filter 不传时沿用这一层原来的过滤条件）。 */
  function refreshNav(connId: string, l: LevelRef, filter?: string) { return loadNav(connId, l, true, filter) }

  /** 这一层的下一页（「加载更多」，沿用这一层的过滤条件）。 */
  async function loadMoreNav(connId: string, l: LevelRef) {
    const k = levelKey(connId, l)
    const cur = nav.value[k]
    if (!cur?.next) return cur
    const r = await fetchNav(connId, l, cur.next, cur.filter || '')
    // 期间这一层被重新取过（换了过滤条件、刷新）：丢弃这一页
    if (nav.value[k] !== cur) return nav.value[k]
    const lv: NavLevel = { nodes: mergeNodes(cur.nodes, r.nodes, !!r.next_cursor), next: r.next_cursor }
    if (cur.filter) lv.filter = cur.filter
    nav.value[k] = lv
    return lv
  }

  /** 这个连接已经加载过的层（换过滤条件时按新条件重新取）。 */
  function loadedLevels(connId: string): LevelRef[] {
    const p = connId + '\u0000'
    const out: LevelRef[] = []
    for (const k of Object.keys(nav.value)) {
      if (!k.startsWith(p)) continue
      const rest = k.slice(p.length)
      const i = rest.indexOf('\u0000')
      try { out.push({ catalog: rest.slice(0, i), path: JSON.parse(rest.slice(i + 1)) }) } catch { /* 不是本模块写的键 */ }
    }
    return out
  }

  function navLevel(connId: string, l: LevelRef): NavLevel | undefined { return nav.value[levelKey(connId, l)] }

  /** 这个连接已加载的全部层（筛选时看有没有匹配的对象）。 */
  function navLevels(connId: string): NavLevel[] {
    const p = connId + '\u0000'
    return Object.entries(nav.value).filter(([k]) => k.startsWith(p)).map(([, v]) => v)
  }

  function invalidate(connId: string) {
    delete dbs.value[connId]
    const p = connId + '\u0000'
    for (const k of Object.keys(dbs.value)) if (k.startsWith(p)) delete dbs.value[k]
    for (const k of Object.keys(objects.value)) if (k.startsWith(p)) delete objects.value[k]
    for (const k of Object.keys(nav.value)) if (k.startsWith(p)) delete nav.value[k]
  }

  watch(() => session.current?.id, () => {
    list.value = []
    dbs.value = {}
    objects.value = {}
    nav.value = {}
    load()
  })

  return { list, folders, drivers, loading, dbs, objects, nav, health, byId, load, loadDrivers, driver, loadDatabases, loadObjects, objectsOf,
    loadNav, refreshNav, loadMoreNav, navLevel, navLevels, loadedLevels, invalidate }
})

/** 打开某个数据库对象对应的标签页（各模块与智能体共用）。catalog 只有 PostgreSQL 这类有 catalog 层的驱动用。 */
export const openers = {
  console(t: ReturnType<typeof import('./tabs').useTabs>, c: Conn, database = '', opts: { sql?: string; fromAI?: boolean; title?: string; catalog?: string } = {}) {
    const params: Record<string, any> = { connectionId: c.id, database, sql: opts.sql || '' }
    if (opts.catalog) params.catalog = opts.catalog
    const where = database ? ' · ' + (opts.catalog ? opts.catalog + '.' : '') + database : ''
    return t.open('console', params, { title: opts.title || `${c.name}${where}`, connectionId: c.id, fromAI: opts.fromAI })
  },
  table(t: ReturnType<typeof import('./tabs').useTabs>, c: Conn, database: string, table: string, params: Record<string, any> = {}, fromAI = false) {
    const key = params.catalog ? `table:${c.id}:${params.catalog}:${database}:${table}` : `table:${c.id}:${database}:${table}`
    return t.open('table', { connectionId: c.id, database, table, ...params }, { title: table, key, connectionId: c.id, fromAI })
  },
}
