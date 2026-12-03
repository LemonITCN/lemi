<script setup lang="ts">
// 对象树：连接（按文件夹分组）→ GET /connections/{cid}/nav 逐层取的节点（docs/drivers.md §3）。
// 关系库（MySQL、SQLite）的库、分组、对象的外观、默认展开、单击 / 双击、右键菜单与改用 /nav 之前一致：
// 库与对象的菜单仍由 openData / copyName 与各模块登记的 treeActions 组成；非关系库节点的菜单与双击按 /nav 给的动作词表生成，
// 驱动可以接管个别动作、追加菜单、改节点的显示名（src/drivers/registry.ts 的 registerDriverUI）。
// 名称过滤：关系库在本地过滤；非关系库的非根层把过滤条件（防抖 300 毫秒）传给 /nav，按别的条件取的层自动重新取。
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import Icon from '@/components/icons/Icon.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import CtxMenu from "@/components/ui/ContextMenu.vue"
import type { MenuItem } from "@/components/ui/Menu.vue"
import ConnectionDialog from './ConnectionDialog.vue'
import ActionDialog from './ActionDialog.vue'
import { useConns, openers, type Conn } from '@/stores/conns'
import { useTabs } from '@/stores/tabs'
import { useSession } from '@/stores/session'
import { useUI } from '@/stores/ui'
import { useToast } from '@/stores/toast'
import { api } from '@/api/client'
import { errorText, i18n } from '@/i18n'
import { confirmDialog } from '@/lib/confirm'
import { copyText } from '@/lib/clipboard'
import { canWriteConn, hasCatalogs, isRelational, languageOf } from '@/lib/dialect'
import { ADMIN_ACTIONS, DANGER_ACTIONS, STRUCTURE_ACTIONS, anyMatch, childLevel, copyNameOf, defaultExpanded, groupKey, levelKey, menuGroups, nodeIcon, pendingLevels,
  ROOT_LEVEL, visibleRows, type LevelRef, type NavNode, type RowsInput, type TreeRow } from '@/lib/nav'
import { openExport, openImport } from '@/modules/dataio/open'
import { openMonitor } from '@/modules/monitor'
import { openDbUsers } from '@/modules/dbusers'
import { openStructure } from '@/modules/structure'
import { openDDL } from '@/modules/ddl'
import { driverUI, navLabelFor, type DriverNodeContext } from '@/drivers'
import { treeActions } from './actions'

const conns = useConns()
const tabs = useTabs()
const session = useSession()
const ui = useUI()
const toast = useToast()
const router = useRouter()
const t = i18n.global.t
const te = i18n.global.te

const filter = ref('')
/** 传给服务端的名称过滤（防抖后的过滤框内容）：非关系库的已展开层按它重新取（Redis 的键模式等），关系库仍在本地过滤 */
const navFilter = ref('')
let filterTimer: ReturnType<typeof setTimeout> | undefined
watch(filter, (v) => {
  clearTimeout(filterTimer)
  filterTimer = setTimeout(() => { navFilter.value = v.trim() }, 300)
})
const expanded = reactive<Record<string, boolean>>({})
const loadingKeys = reactive<Record<string, boolean>>({})
const errors = reactive<Record<string, string>>({})
const dialog = ref<{ open: boolean; conn?: Conn | null }>({ open: false })
const selected = ref('')
const act = ref<{ conn: Conn; node: NavNode; action: string; level: LevelRef } | null>(null)

onMounted(() => { if (!conns.list.length) conns.load() })

const tree = computed(() => {
  const q = filter.value.trim().toLowerCase()
  const byFolder: Record<string, Conn[]> = {}
  for (const c of conns.list) {
    // 过滤：连接名不匹配时看已加载的对象名
    if (q && !c.name.toLowerCase().includes(q) && !anyMatch(conns.navLevels(c.id), q)) continue
    ;(byFolder[c.folder] ||= []).push(c)
  }
  return Object.keys(byFolder).sort().map((f) => ({ folder: f, items: byFolder[f] }))
})

// ---------- 展开与加载 ----------

/** 节点的状态键（展开、加载中、错误、选中） */
const nk = (c: Conn, n: NavNode) => `n:${c.id}\u0000${n.key}`
const mk = (c: Conn, l: LevelRef) => 'm:' + levelKey(c.id, l)

function isExpanded(c: Conn, n: NavNode) {
  const v = expanded[nk(c, n)]
  return v === undefined ? defaultExpanded(n) : v
}

/** 这个连接的层要带给服务端的过滤条件：非关系库的非根层用当前过滤条件，其余不带。 */
function serverFilter(c: Conn, l: LevelRef): string { return !isRelational(c) && l.path.length > 0 ? navFilter.value : '' }

function rowsInput(c: Conn): RowsInput {
  // 关系库连接设置了默认库时只显示这个库（有 catalog 层的驱动里 database 参数是 catalog，不按它过滤）
  const only = isRelational(c) && !hasCatalogs(c) ? c.params?.database : ''
  // 非关系库：按别的过滤条件取的层算作还没加载（展开着的会按当前条件自动重新取，见 pending）
  const get = (l: LevelRef) => {
    const lv = conns.navLevel(c.id, l)
    return lv && (lv.filter || '') !== serverFilter(c, l) ? undefined : lv
  }
  return { get, expanded: (n) => isExpanded(c, n), filter: filter.value, onlyDatabase: only || undefined }
}

function rowsFor(c: Conn): TreeRow[] { return visibleRows(ROOT_LEVEL, rowsInput(c)) }

/** 加载一层：加载中转圈，出错显示在节点下方；SSH 主机密钥未确认时打开连接设置。 */
async function withLoad(key: string, c: Conn, fn: () => Promise<any>) {
  loadingKeys[key] = true
  delete errors[key]
  try {
    await fn()
  } catch (e: any) {
    errors[key] = errorText(e)
    if ((e?.code === 'ssh_host_key_unknown' || e?.code === 'ssh_host_key_mismatch') && c.access === 'manage') dialog.value = { open: true, conn: c }
  } finally {
    loadingKeys[key] = false
  }
}

function toggleFolder(f: string) { expanded['f:' + f] = expanded['f:' + f] === false }

function toggleConn(c: Conn) {
  const key = 'c:' + c.id
  expanded[key] = !expanded[key]
  if (expanded[key]) withLoad(key, c, () => conns.loadNav(c.id, ROOT_LEVEL))
}

function toggleNode(c: Conn, n: NavNode) {
  const k = nk(c, n)
  const open = !isExpanded(c, n)
  expanded[k] = open
  if (open && !Array.isArray(n.children) && !conns.navLevel(c.id, childLevel(n))) withLoad(k, c, () => conns.loadNav(c.id, childLevel(n), false, serverFilter(c, childLevel(n))))
}

// 刷新连接、编辑连接后缓存被清掉：已展开的连接与节点自动补取（出错或正在取的跳过）
const pending = computed(() => {
  const out: { c: Conn; n?: NavNode }[] = []
  for (const c of conns.list) {
    if (!expanded['c:' + c.id]) continue
    if (!conns.navLevel(c.id, ROOT_LEVEL)) {
      out.push({ c })
      continue
    }
    const inp = rowsInput(c)
    for (const n of pendingLevels(visibleRows(ROOT_LEVEL, inp), inp)) out.push({ c, n })
  }
  return out
})
watch(pending, (list) => {
  for (const { c, n } of list) {
    const k = n ? nk(c, n) : 'c:' + c.id
    if (loadingKeys[k] || errors[k]) continue
    withLoad(k, c, () => (n ? conns.loadNav(c.id, childLevel(n), false, serverFilter(c, childLevel(n))) : conns.loadNav(c.id, ROOT_LEVEL)))
  }
})

async function loadMore(c: Conn, l: LevelRef) {
  const k = mk(c, l)
  if (loadingKeys[k]) return
  await withLoad(k, c, () => conns.loadMoreNav(c.id, l))
  if (errors[k]) toast.error(errors[k])
  delete errors[k]
}

/** 重新取节点的下一层（关系库的库：设计器、ER 图等模块用的对象列表也一起刷新）。 */
function refreshNode(c: Conn, n: NavNode) {
  withLoad(nk(c, n), c, async () => {
    await conns.refreshNav(c.id, childLevel(n), serverFilter(c, childLevel(n)))
    const db = n.ref?.db || n.name
    if (isRelational(c) && n.kind === 'database' && !n.ref?.catalog && conns.objects[c.id + '\u0000' + db]) await conns.loadObjects(c.id, db, true, { nav: false })
  })
}

// ---------- 打开与动作 ----------

/** 关系库旧对象树就有的节点类型：菜单与双击沿用原来的写法。 */
const LEGACY_KINDS = new Set(['database', 'folder', 'table', 'view', 'procedure', 'function', 'trigger', 'event'])
const legacy = (c: Conn, n: NavNode) => isRelational(c) && LEGACY_KINDS.has(n.kind)

const dbOf = (n: NavNode) => n.ref?.db || ''
const objOf = (n: NavNode) => n.ref?.table || n.name
const catOf = (n: NavNode) => n.ref?.catalog || ''
const catParams = (n: NavNode): Record<string, any> => (catOf(n) ? { catalog: catOf(n) } : {})

function onNodeClick(c: Conn, r: TreeRow) {
  const n = r.node!
  if (n.expandable) { toggleNode(c, n); return }
  selected.value = nk(c, n)
  if (ui.isMobile) openNode(c, n, r.level)
}

function onNodeDbl(c: Conn, r: TreeRow) {
  if (!r.node!.expandable || r.node!.open) openNode(c, r.node!, r.level)
}

/** 双击：按节点的 open 动作打开（关系库：表、视图打开数据，例程、触发器、事件打开 DDL）。 */
function openNode(c: Conn, n: NavNode, level?: LevelRef) {
  selected.value = nk(c, n)
  if (!n.open) return
  if (legacy(c, n) && n.open === 'ddl') {
    openDDL(c, dbOf(n), n.kind, objOf(n), catOf(n))
    return
  }
  runAction(c, n, n.open, level)
}

function copyName(n: NavNode) {
  copyText(copyNameOf(n)).then((ok) => { if (ok) toast.success(t('common.copied')) })
}

/** 驱动界面扩展（registerDriverUI）用的节点上下文。 */
function driverCtx(c: Conn, n: NavNode, level?: LevelRef): DriverNodeContext {
  return { conn: c, node: n, level, canWrite: canWriteConn(c), canManage: c.access === 'manage', refresh: () => afterAction(c, n, '', level) }
}

/** 执行动作词表里的一个动作（非关系库节点的菜单与双击）。驱动接管了的动作交给驱动。 */
function runAction(c: Conn, n: NavNode, a: string, level?: LevelRef) {
  const db = dbOf(n)
  const custom = driverUI(c.driver)?.actions?.[a]
  if (custom) { custom(driverCtx(c, n, level)); return }
  switch (a) {
    case 'data': openers.table(tabs, c, db, objOf(n), catParams(n)); return
    case 'console': openers.console(tabs, c, db, catParams(n)); return
    case 'ddl': openDDL(c, db, n.kind, objOf(n), catOf(n)); return
    case 'copy_name': copyName(n); return
    case 'refresh':
      if (n.expandable) refreshNode(c, n)
      else if (level) conns.refreshNav(c.id, level).catch((e) => toast.error(errorText(e)))
      return
    case 'export': openExport({ conn: c, database: db, table: n.ref?.table ? objOf(n) : undefined, catalog: catOf(n) }); return
    case 'import':
      openImport({ conn: c, database: db, table: objOf(n), catalog: catOf(n) }).then((r) => { if (r?.inserted && level) conns.refreshNav(c.id, level).catch(() => {}) })
      return
    case 'monitor': openMonitor(c); return
    case 'users': openDbUsers(c); return
    case 'backup': router.push({ path: '/backups/plans', query: { connection: c.id } }); return
  }
  if (STRUCTURE_ACTIONS[a]) {
    openStructure(c, { database: db, name: objOf(n), catalog: catOf(n), section: STRUCTURE_ACTIONS[a] })
    return
  }
  if (ADMIN_ACTIONS.has(a) && level) act.value = { conn: c, node: n, action: a, level }
}

/** 管理动作执行完：刷新节点所在的层与节点自己的下一层；删除、改名后关掉这个对象的标签。 */
function onActionDone() {
  const a = act.value
  if (!a) return
  afterAction(a.conn, a.node, a.action, a.level)
}

function afterAction(c: Conn, n: NavNode, action: string, level?: LevelRef) {
  if (level) conns.refreshNav(c.id, level).catch(() => {})
  if (n.expandable && conns.navLevel(c.id, childLevel(n))) conns.refreshNav(c.id, childLevel(n)).catch(() => {})
  if (action === 'drop' || action === 'rename' || action === 'drop_database') {
    const db = dbOf(n)
    for (const x of [...tabs.tabs]) {
      const p = x.params || {}
      if (x.connectionId !== c.id || (p.catalog || '') !== catOf(n) || p.database !== db) continue
      if (action === 'drop_database' || p.table === objOf(n) || p.name === objOf(n)) {
        if (x.type === 'table' || x.type === 'structure') tabs.close(x.id)
      }
    }
  }
}

const ACTION_ICONS: Record<string, string> = {
  data: 'table', console: 'terminal', ddl: 'code', design: 'columns', indexes: 'index', mapping: 'schema', settings: 'settings', stats: 'chart',
  export: 'download', import: 'upload', new_table: 'plus', new_collection: 'plus', new_key: 'plus', new_index: 'plus', create_database: 'plus',
  rename: 'edit', ttl: 'clock', monitor: 'pulse', users: 'users', backup: 'archive', copy_name: 'copy', refresh: 'refresh',
  truncate: 'filter-x', delete_keys: 'trash', flush: 'trash', drop: 'trash', drop_database: 'trash',
}

/** 非关系库节点的右键菜单：按动作词表分组生成，没有写权限时不显示写操作；驱动追加的菜单项插在危险操作之前。 */
function navMenu(c: Conn, n: NavNode, level: LevelRef): MenuItem[] {
  const items: MenuItem[] = []
  const groups = menuGroups(n, { canWrite: canWriteConn(c), canManage: c.access === 'manage' })
  const extra = driverUI(c.driver)?.menu?.(driverCtx(c, n, level)) || []
  const dangerLast = groups.length > 0 && groups[groups.length - 1].every((a) => DANGER_ACTIONS.has(a))
  if (extra.length) groups.splice(dangerLast ? groups.length - 1 : groups.length, 0, [])
  groups.forEach((g, i) => {
    if (i) items.push({ separator: true })
    if (!g.length) items.push(...extra)
    for (const a of g) items.push({ label: t('explorer.act.' + a), icon: ACTION_ICONS[a], danger: DANGER_ACTIONS.has(a), run: () => runAction(c, n, a, level) })
  })
  return items
}

function envClass(c: Conn) { return c.env ? 'env-' + c.env : '' }

function connMenu(c: Conn): MenuItem[] {
  const items: MenuItem[] = [
    { label: t('explorer.newConsole'), icon: 'terminal', run: () => { openers.console(tabs, c); if (ui.isMobile) ui.rail = ui.rail } },
    { label: t('common.refresh'), icon: 'refresh', run: () => refreshConn(c) },
    { label: t('explorer.test'), icon: 'plug', run: () => testConn(c) },
    ...treeActions('connection', { conn: c }),
  ]
  if (c.access === 'manage') {
    items.push({ separator: true }, { label: t('common.edit'), icon: 'edit', run: () => (dialog.value = { open: true, conn: c }) },
      { label: t('common.delete'), icon: 'trash', danger: true, run: () => removeConn(c) })
  }
  return items
}

function dbMenu(c: Conn, n: NavNode): MenuItem[] {
  const db = n.ref?.db || n.name
  return [
    { label: t('explorer.newConsole'), icon: 'terminal', run: () => openers.console(tabs, c, db, catParams(n)) },
    { label: t('common.refresh'), icon: 'refresh', run: () => refreshNode(c, n) },
    ...treeActions('database', { conn: c, database: db, catalog: catOf(n) || undefined, node: n }),
  ]
}

function objMenu(c: Conn, n: NavNode): MenuItem[] {
  const db = dbOf(n)
  const name = objOf(n)
  const items: MenuItem[] = []
  if (n.kind === 'table' || n.kind === 'view') items.push({ label: t('explorer.openData'), icon: 'table', run: () => openers.table(tabs, c, db, name, catParams(n)) })
  items.push({ label: t('explorer.copyName'), icon: 'copy', run: () => navigator.clipboard.writeText(name) })
  items.push(...treeActions(n.kind, { conn: c, database: db, name, object: { name, comment: n.comment, size_bytes: n.size_bytes }, catalog: catOf(n) || undefined, node: n }))
  return items
}

/** 节点的右键菜单（关系库的分组文件夹没有菜单）。 */
function menuFor(c: Conn, r: TreeRow): MenuItem[] {
  const n = r.node!
  if (legacy(c, n)) {
    if (n.kind === 'folder') return []
    if (n.kind === 'database') return dbMenu(c, n)
    return objMenu(c, n)
  }
  return navMenu(c, n, r.level)
}

// ---------- 节点显示 ----------

function label(c: Conn, n: NavNode): string {
  const custom = navLabelFor(c.driver, n)
  if (custom) return custom
  const k = groupKey(n)
  return k && te(k) ? t(k) : n.name
}

/** 灰色附注：分组为对象数，库为大小，其余为服务端给的附注。 */
function metaText(n: NavNode): string {
  if (n.kind === 'folder') return n.count !== undefined && n.count !== null ? String(n.count) : n.detail || ''
  if (n.kind === 'database' || n.kind === 'catalog') return n.size_bytes ? fmtSize(n.size_bytes) : n.detail || ''
  return n.detail || ''
}

/** 库与分组总是占一个附注位（旧对象树如此，转圈的位置不变）。 */
const container = (n: NavNode) => n.expandable

const pad = (folder: string, depth: number) => (folder ? 34 : 22) + depth * 16

async function refreshConn(c: Conn) {
  const key = 'c:' + c.id
  conns.invalidate(c.id)
  if (!expanded[key]) return
  // 先标上加载中，免得自动补取再取一次根层；展开着的下一层在根层回来后自动补取
  loadingKeys[key] = true
  delete errors[key]
  try {
    await conns.loadNav(c.id, ROOT_LEVEL, true)
  } catch (e) {
    errors[key] = errorText(e)
    toast.error(errors[key])
  } finally {
    loadingKeys[key] = false
  }
}

async function testConn(c: Conn) {
  try {
    const r = await api.post(`/connections/${c.id}/test`)
    toast.success(t('explorer.testOk', { product: r.server.product, version: r.server.version, ms: r.latency_ms }))
  } catch (e) {
    toast.error(errorText(e))
  }
}

async function removeConn(c: Conn) {
  if (!(await confirmDialog({ title: t('explorer.deleteTitle', { name: c.name }), message: t('explorer.deleteHint'), danger: true, okText: t('common.delete') }))) return
  try {
    await api.del(`/connections/${c.id}`)
    tabs.closeForConnection(c.id)
    await conns.load()
  } catch (e) {
    toast.error(errorText(e))
  }
}

function onSaved() {
  dialog.value = { open: false }
  conns.load()
}

const canCreate = computed(() => session.atLeast('admin'))
const fmtSize = (n?: number) => {
  if (!n) return ''
  const u = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  let v = n
  while (v >= 1024 && i < u.length - 1) { v /= 1024; i++ }
  return v.toFixed(v < 10 && i > 0 ? 1 : 0) + ' ' + u[i]
}
</script>

<template>
  <div class="explorer">
    <div class="lm-panel-head">
      <span>{{ $t('explorer.title') }}</span>
      <span class="lm-spacer" />
      <IconBtn v-if="canCreate" icon="plus" :label="$t('explorer.newConnection')" :size="15" @click="dialog = { open: true, conn: null }" />
      <IconBtn icon="refresh" :label="$t('common.refresh')" :size="15" @click="conns.load()" />
    </div>
    <div class="search">
      <Icon name="search" :size="14" />
      <input v-model="filter" :placeholder="$t('explorer.filter')" spellcheck="false" />
    </div>
    <div class="tree" role="tree">
      <div v-if="!conns.list.length && !conns.loading" class="lm-empty">
        <p>{{ $t('explorer.empty') }}</p>
        <button v-if="canCreate" class="link" @click="dialog = { open: true, conn: null }">{{ $t('explorer.newConnection') }}</button>
      </div>
      <template v-for="g in tree" :key="g.folder">
        <div v-if="g.folder" class="node folder" @click="toggleFolder(g.folder)">
          <Icon :name="expanded['f:' + g.folder] === false ? 'chevron-right' : 'chevron-down'" :size="12" class="tw" />
          <Icon name="folder" :size="15" />
          <span class="lm-ellipsis">{{ g.folder }}</span>
        </div>
        <template v-if="!g.folder || expanded['f:' + g.folder] !== false">
          <div v-for="c in g.items" :key="c.id" class="conn" :class="envClass(c)">
            <CtxMenu :items="connMenu(c)" :width="220">
              <div class="node" :style="{ paddingLeft: g.folder ? '18px' : '6px' }" :class="{ prod: c.env === 'prod' }" @click="toggleConn(c)">
                <Icon :name="expanded['c:' + c.id] ? 'chevron-down' : 'chevron-right'" :size="12" class="tw" />
                <span class="cdot" :style="{ background: c.color || 'var(--text-3)' }" />
                <Icon :name="c.driver === 'sqlite' ? 'file' : 'server'" :size="15" />
                <span class="lm-ellipsis name">{{ c.name }}</span>
                <span v-if="c.env" class="lm-badge" :class="{ danger: c.env === 'prod', warning: c.env === 'test', success: c.env === 'dev' }">{{ $t('explorer.env.' + c.env) }}</span>
                <Icon v-if="c.read_only || c.access === 'read'" name="lock" :size="12" class="ro" />
                <span v-if="conns.health[c.id]" class="hdot" :class="conns.health[c.id].status" />
                <span v-if="loadingKeys['c:' + c.id]" class="spin" />
              </div>
            </CtxMenu>
            <div v-if="errors['c:' + c.id]" class="err" :style="{ paddingLeft: (g.folder ? 40 : 28) + 'px' }">{{ errors['c:' + c.id] }}</div>
            <template v-if="expanded['c:' + c.id]">
              <template v-for="r in rowsFor(c)" :key="r.id">
                <div v-if="r.type === 'more'" class="node more" :style="{ paddingLeft: pad(g.folder, r.depth) + 'px' }" @click="loadMore(c, r.level)">
                  <Icon name="more" :size="14" />
                  <span class="lm-ellipsis">{{ $t('explorer.loadMore') }}</span>
                  <span v-if="loadingKeys[mk(c, r.level)]" class="spin" />
                </div>
                <template v-else>
                  <CtxMenu :items="menuFor(c, r)" :width="220" :disabled="legacy(c, r.node!) ? r.node!.kind === 'folder' : !r.node!.actions?.length">
                    <div class="node" :class="{ leaf: !r.node!.expandable, sel: !r.node!.expandable && selected === nk(c, r.node!), sys: r.node!.system }"
                      :style="{ paddingLeft: pad(g.folder, r.depth) + 'px' }" :title="r.node!.expandable ? undefined : r.node!.comment || r.node!.name"
                      @click="onNodeClick(c, r)" @dblclick="onNodeDbl(c, r)">
                      <Icon v-if="r.node!.expandable" :name="isExpanded(c, r.node!) ? 'chevron-down' : 'chevron-right'" :size="12" class="tw" />
                      <Icon :name="nodeIcon(r.node!)" :size="r.node!.kind === 'database' || r.node!.kind === 'catalog' ? 15 : 14" />
                      <span class="lm-ellipsis" :class="{ name: r.node!.kind !== 'folder' }">{{ label(c, r.node!) }}</span>
                      <span v-if="r.node!.comment && !r.node!.expandable" class="meta cmt lm-ellipsis">{{ r.node!.comment }}</span>
                      <span v-if="container(r.node!) || metaText(r.node!)" class="meta" :class="{ after: r.node!.comment && !r.node!.expandable }">{{ metaText(r.node!) }}</span>
                      <span v-if="r.node!.badge" class="nbadge" :class="{ after: (r.node!.comment && !r.node!.expandable) || container(r.node!) || metaText(r.node!) }">{{ r.node!.badge }}</span>
                      <span v-if="loadingKeys[nk(c, r.node!)]" class="spin" />
                    </div>
                  </CtxMenu>
                  <div v-if="errors[nk(c, r.node!)]" class="err" :style="{ paddingLeft: pad(g.folder, r.depth) + 22 + 'px' }">{{ errors[nk(c, r.node!)] }}</div>
                </template>
              </template>
            </template>
          </div>
        </template>
      </template>
    </div>
    <ConnectionDialog v-if="dialog.open" v-model:open="dialog.open" :conn="dialog.conn || null" @saved="onSaved" />
    <ActionDialog v-if="act" :conn="act.conn" :node="act.node" :action="act.action" :lang="languageOf(act.conn)" @done="onActionDone" @close="act = null" />
  </div>
</template>

<style scoped>
.explorer { flex: 1; display: flex; flex-direction: column; min-height: 0; }
.search { display: flex; align-items: center; gap: 6px; margin: 8px; padding: 0 8px; height: 28px; border-radius: var(--radius-m); background: var(--bg); border: 1px solid var(--border); color: var(--text-3); }
.search input { flex: 1; border: 0; background: none; outline: none; font-size: 12.5px; color: var(--text); min-width: 0; }
.tree { flex: 1; overflow: auto; padding-bottom: 24px; font-size: 13px; }
.node { display: flex; align-items: center; gap: 5px; height: 24px; padding-right: 8px; cursor: default; user-select: none; white-space: nowrap; color: var(--text); }
.node:hover { background: var(--bg-hover); }
.node.sel { background: var(--accent-soft); }
.node.sys { color: var(--text-2); }
.node .lm-icon { color: var(--text-2); flex: none; }
.tw { color: var(--text-3) !important; }
.node.leaf { padding-left: 54px; }
.node.more { color: var(--text-3); cursor: pointer; }
.node.more:hover { color: var(--accent); }
.name { min-width: 0; }
.meta { margin-left: auto; color: var(--text-3); font-size: 11px; padding-left: 8px; }
.meta.cmt { max-width: 45%; }
.meta.after { margin-left: 0; }
.nbadge { margin-left: auto; flex: none; height: 16px; line-height: 16px; padding: 0 5px; border-radius: 8px; background: var(--bg-active); color: var(--text-2); font-size: 10.5px; font-family: var(--font-mono); }
.nbadge.after { margin-left: 6px; }
.folder { padding-left: 6px; font-weight: 500; }
.cdot { width: 3px; height: 14px; border-radius: 2px; flex: none; }
.node.prod { box-shadow: inset 2px 0 0 var(--danger); }
.ro { color: var(--text-3) !important; }
.hdot { width: 7px; height: 7px; border-radius: 50%; margin-left: 4px; background: var(--text-3); flex: none; }
.hdot.up { background: var(--success); }
.hdot.down { background: var(--danger); }
.err { color: var(--danger); font-size: 12px; padding: 2px 8px 6px; white-space: normal; }
.spin { width: 11px; height: 11px; border-radius: 50%; border: 2px solid var(--text-3); border-right-color: transparent; animation: spin .7s linear infinite; margin-left: 4px; flex: none; }
@keyframes spin { to { transform: rotate(360deg); } }
.link { border: 0; background: none; color: var(--accent); }
@media (max-width: 760px) { .node { height: 36px; font-size: 14px; } }
</style>
