<script setup lang="ts">
// Redis 键视图（docs/drivers/redis.md §8）：表格标签的专用视图（registerDriverUI 的 dataView）。
// 上方键信息（类型、TTL 可改、编码、内存、长度）与键操作（刷新、改名、删除、在控制台打开、导出导入），下方按类型：
// string 值编辑器；hash / list / set / zset 表格编辑（字段 / 成员模式过滤、按分数排序、列表插入首尾）；
// stream 条目表格 + 消费组侧栏；ReJSON 树编辑；其他类型只读说明。修改一律走 /data/apply（WATCH + MULTI，带旧值核对）。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import DataGrid from '@/modules/grid/DataGrid.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Btn from '@/components/ui/Btn.vue'
import Modal from '@/components/ui/Modal.vue'
import Icon from '@/components/icons/Icon.vue'
import Segmented from '@/components/ui/Segmented.vue'
import TextField from '@/components/ui/TextField.vue'
import InfoTip from '@/components/ui/InfoTip.vue'
import SqlView from '@/components/code/SqlView.vue'
import StringEditor from './StringEditor.vue'
import JsonDocEditor from './JsonDocEditor.vue'
import StreamGroups from './StreamGroups.vue'
import type { Tab } from '@/modules/registry'
import { formatBytes, type Cell, type KeyInfo, type QueryResult } from '@/lib/meta'
import { isJsonCell } from '@/lib/cells'
import { api, ApiError } from '@/api/client'
import { useConns, openers } from '@/stores/conns'
import { useTabs } from '@/stores/tabs'
import { useToast } from '@/stores/toast'
import { useUI } from '@/stores/ui'
import { canWriteConn } from '@/lib/dialect'
import { confirmDialog } from '@/lib/confirm'
import { openDialog } from '@/lib/dialogs'
import { copyText } from '@/lib/clipboard'
import { registerTabState, unregisterTabState } from '@/stores/tabstate'
import { errorText, i18n } from '@/i18n'
import { plainText } from '@/modules/grid/model'
import { openExport, openImport } from '@/modules/dataio/open'
import { COLLECTION_KINDS, keyKind, prepareChanges, readCommand, shortDuration, type ChangeReq, type PairRow, type StreamGroup } from './keyview'

const props = defineProps<{ tab: Tab; active: boolean }>()
const conns = useConns()
const tabs = useTabs()
const toast = useToast()
const ui = useUI()
const t = i18n.global.t

const conn = computed(() => conns.byId[props.tab.params.connectionId])
const db = computed<string>(() => props.tab.params.database || '0')
const key = computed<string>(() => props.tab.params.table || '')
const writable = computed(() => !!conn.value && canWriteConn(conn.value))

const result = ref<QueryResult | null>(null)
const info = ref<KeyInfo | null>(null)
const loading = ref(false)
const error = ref('')
const gone = ref(false)
const where = ref<string>(props.tab.params.where || '')
const sortDir = ref<string>(props.tab.params.sortDir || 'asc')
const limit = ref<number>(props.tab.params.limit || 500)
const offset = ref(0)
const cursor = ref('')
let cursorStack: string[] = []
let baseStack: number[] = []
const rowBase = ref(0)
const changes = ref(0)
const editorDirty = ref(false)
const submitting = ref(false)
const preview = ref<string[] | null>(null)
const previewAtomic = ref(true)
const showGroups = ref(!ui.isMobile)
const grid = ref<InstanceType<typeof DataGrid>>()
let loadSeq = 0
let loadedOnce: Promise<void> | null = null

const kind = computed(() => keyKind(info.value?.type))
const collection = computed(() => COLLECTION_KINDS.has(kind.value))
const editable = computed(() => !!result.value?.editable?.ok && writable.value)
const supportsWhere = computed(() => kind.value === 'hash' || kind.value === 'set' || kind.value === 'zset')
const supportsOrder = computed(() => kind.value === 'stream' || (kind.value === 'zset' && !where.value.trim()))
const gridEditable = computed(() => editable.value && ['hash', 'list', 'set', 'zset'].includes(kind.value))
const keyCols = computed(() => result.value?.editable?.key || [])
const cursorPaging = computed(() => !!cursor.value || !!result.value?.cursor)
const groups = computed<StreamGroup[]>(() => (info.value?.extra?.groups as StreamGroup[]) || [])

function orderBy(): string {
  if (kind.value === 'stream') return `id:${sortDir.value}`
  if (kind.value === 'zset' && !where.value.trim()) return `score:${sortDir.value}`
  return ''
}

// ---------- 加载 ----------

/** 有没提交的修改时先确认放弃 */
async function confirmDiscard(): Promise<boolean> {
  if (changes.value <= 0 && !editorDirty.value) return true
  return confirmDialog({ title: t('table.discardTitle'), message: t('table.discardHint', { n: changes.value || 1 }), danger: true, okText: t('table.discard') })
}

async function load(opts: { keep?: boolean; force?: boolean } = {}) {
  if (!conn.value || !key.value) return
  if (!opts.force && !(await confirmDiscard())) return
  if (!opts.keep) {
    offset.value = 0
    cursor.value = ''
    cursorStack = []
    baseStack = []
    rowBase.value = 0
  }
  const seq = ++loadSeq
  loading.value = true
  error.value = ''
  tabs.setParams(props.tab.id, { where: where.value, sortDir: sortDir.value, limit: limit.value })
  const p = (async () => {
    try {
      const body: Record<string, any> = { db: db.value, table: key.value, limit: limit.value, offset: offset.value }
      // 第一次加载还不知道类型：按类型才有的过滤与排序等拿到类型后再带
      if (info.value) {
        if (supportsWhere.value && where.value.trim()) body.where = where.value.trim()
        const ob = orderBy()
        if (ob) body.order_by = ob
      }
      if (cursor.value) body.cursor = cursor.value
      const r = await api.post(`/connections/${conn.value!.id}/data/query`, body)
      if (seq !== loadSeq) return
      const firstTime = !info.value
      result.value = r.result
      info.value = r.key_info || null
      gone.value = false
      editorDirty.value = false
      // 恢复的标签带着过滤或倒序：知道类型以后按它重新取
      if (firstTime && info.value && ((supportsWhere.value && where.value.trim()) || orderBy().endsWith(':desc'))) {
        loading.value = false
        await load({ force: true })
      }
    } catch (e) {
      if (seq !== loadSeq) return
      if (e instanceof ApiError && e.status === 404) {
        gone.value = true
        result.value = null
      } else {
        error.value = errorText(e)
      }
    } finally {
      if (seq === loadSeq) loading.value = false
    }
  })()
  loadedOnce = p
  await p
}

async function page(dir: number) {
  if (!(await confirmDiscard())) return
  if (dir > 0) {
    if (result.value?.cursor) {
      cursorStack.push(cursor.value)
      baseStack.push(rowBase.value)
      rowBase.value += result.value.rows?.length || 0
      cursor.value = result.value.cursor
    } else {
      offset.value += limit.value
    }
  } else if (cursorStack.length) {
    cursor.value = cursorStack.pop() || ''
    rowBase.value = baseStack.pop() || 0
  } else {
    offset.value = Math.max(0, offset.value - limit.value)
  }
  load({ keep: true, force: true })
}
const canPrev = computed(() => (cursorPaging.value ? cursorStack.length > 0 : offset.value > 0))
const rowOffset = computed(() => (cursorPaging.value ? rowBase.value : offset.value))

// ---------- 提交 ----------

/** 提交一组修改；dry 只取将执行的命令。成功返回 true（并重新加载当前页）。 */
async function apply(list: ChangeReq[], opts: { dry?: boolean; reload?: boolean } = {}): Promise<boolean> {
  if (!conn.value || !list.length) return false
  submitting.value = true
  try {
    const r = await api.post(`/connections/${conn.value.id}/data/apply`, { db: db.value, table: key.value, changes: list, dry_run: !!opts.dry })
    const atomic = r.atomic !== false
    if (opts.dry) {
      preview.value = r.statements || []
      previewAtomic.value = atomic
      return true
    }
    if (r.failed_at >= 0) {
      if (!atomic && r.applied > 0) {
        toast.error(t('table.applyFailedPartial', { n: r.failed_at + 1, applied: r.applied, err: r.error }))
        await load({ keep: true, force: true })
      } else {
        toast.error(t(atomic ? 'table.applyFailed' : 'table.applyFailedNone', { n: r.failed_at + 1, err: r.error }))
      }
      return false
    }
    preview.value = null
    toast.success(t('table.applied', { n: r.applied }))
    if (opts.reload !== false) await load({ keep: true, force: true })
    return true
  } catch (e) {
    toast.error(errorText(e))
    return false
  } finally {
    submitting.value = false
  }
}

async function prodOK(n: number): Promise<boolean> {
  if (conn.value?.env !== 'prod') return true
  return confirmDialog({ title: t('table.prodTitle'), message: t('table.prodHint', { n, name: conn.value.name }), danger: true, okText: t('table.submit') })
}

async function submitGrid(dry: boolean) {
  const list = grid.value?.buildChanges() || []
  if (!list.length) return
  if (!dry && !(await prodOK(list.length))) return
  await apply(prepareChanges(kind.value, list, result.value?.columns || [], result.value?.rows || []), { dry })
}

async function submitPreview() {
  if (kind.value === 'string' || kind.value === 'json') { preview.value = null; return }
  await submitGrid(false)
}

/** 字符串保存：带上原值让服务端核对（值被截断时不带） */
async function saveString(v: Cell, old: Cell | undefined) {
  if (!(await prodOK(1))) return
  const ch: ChangeReq = { op: 'update', key: {}, set: { value: v } }
  if (old !== undefined) ch.old = { value: old }
  await apply([ch])
}

async function saveJson(doc: unknown, old: Cell | undefined) {
  if (!(await prodOK(1))) return
  const ch: ChangeReq = { op: 'update', key: {}, set: { json: { $json: doc } } }
  if (isJsonCell(old)) ch.old = { json: old }
  await apply([ch])
}

async function loadCell(column: string, k: Record<string, any>): Promise<Cell> {
  const r = await api.post(`/connections/${conn.value!.id}/data/cell`, { db: db.value, table: key.value, column, key: k })
  return r.value
}

async function loadFull(r: number, c: number): Promise<Cell> {
  const cols = result.value!.columns!
  const k: Record<string, any> = {}
  for (const kc of keyCols.value) {
    const i = cols.findIndex((x) => (x.origin || x.name) === kc)
    k[kc] = grid.value?.value(r, i) ?? null
  }
  return loadCell(cols[c].origin || cols[c].name, k)
}

// ---------- 键操作 ----------

const ttlModal = ref<{ value: string } | null>(null)
const renameModal = ref<{ value: string } | null>(null)
const pushModal = ref<{ head: boolean; value: string } | null>(null)
const entryModal = ref<{ id: string; rows: PairRow[] } | null>(null)
const groupModal = ref<{ name: string; id: string } | null>(null)

async function setTtl(sec: number) {
  if (!Number.isFinite(sec) || sec === 0 || (sec < 0 && sec !== -1)) { toast.error(t('redis.key.badTtl')); return }
  if (await apply([sec < 0 ? { op: 'persist' } : { op: 'expire', args: { ttl: Math.floor(sec) } }])) ttlModal.value = null
}

async function doRename() {
  const m = renameModal.value
  const name = m?.value ?? ''
  if (!m || !name || name === key.value) { renameModal.value = null; return }
  if (!(await prodOK(1))) return
  if (!(await apply([{ op: 'rename', args: { new_name: name } }], { reload: false }))) return
  renameModal.value = null
  tabs.setParams(props.tab.id, { table: name })
  tabs.update(props.tab.id, { title: name, key: `table:${conn.value!.id}:${db.value}:${name}` })
  refreshTree()
  await load({ force: true })
}

async function deleteKey() {
  const c = conn.value
  if (!c) return
  const comp = (await import('@/modules/dataio/TypeConfirmDialog.vue')).default
  const ok = await openDialog<boolean>(comp, {
    title: t('redis.key.deleteTitle', { name: key.value }), message: t('redis.key.deleteHint'),
    prompt: t('redis.key.typeToConfirm'), expected: key.value, okText: t('redis.key.delete'),
  })
  if (!ok) return
  if (c.env === 'prod' && !(await confirmDialog({ title: t('dataio.prodDangerTitle'), message: t('explorer.actProdHint', { conn: c.name }), danger: true, okText: t('common.confirm') }))) return
  try {
    const r = await api.post(`/connections/${c.id}/actions`, { action: 'drop', db: db.value, table: key.value, execute: true })
    if ((r.failed_at ?? -1) >= 0) { toast.error(r.error || t('redis.key.deleteFailed')); return }
    toast.success(t('redis.key.deleted', { name: key.value }))
    refreshTree()
    tabs.close(props.tab.id)
  } catch (e) {
    toast.error(errorText(e))
  }
}

/** 键改名、删除后刷新对象树里这个库已经展开的层（不知道键在哪个文件夹里，刷新整个库的已加载层）。 */
function refreshTree() {
  const c = conn.value
  if (!c) return
  for (const l of conns.loadedLevels(c.id)) if (l.path[0] === db.value) conns.refreshNav(c.id, l).catch(() => {})
}

async function doPush() {
  const m = pushModal.value
  if (!m) return
  if (await apply([{ op: m.head ? 'lpush' : 'rpush', args: { value: m.value } }])) pushModal.value = null
}

function addEntryRow() { entryModal.value?.rows.push({ a: '', b: '' }) }
async function doAddEntry() {
  const m = entryModal.value
  if (!m) return
  // [[字段, 值], …]：按填写的顺序写入（JS 对象会把整数样的字段名排到前面），同名字段也都保留
  const fields: [string, string][] = []
  for (const r of m.rows) {
    if (r.a === '' && r.b === '') continue
    if (r.a === '') { toast.error(t('redis.newKey.needField')); return }
    fields.push([r.a, r.b])
  }
  if (!fields.length) { toast.error(t('redis.newKey.needValue')); return }
  if (await apply([{ op: 'xadd', args: { id: m.id.trim() || '*', fields } }])) entryModal.value = null
}

async function deleteEntries() {
  const sel = grid.value?.selection()
  const cols = result.value?.columns || []
  const idc = cols.findIndex((c) => (c.origin || c.name) === 'id')
  if (!sel || idc < 0) return
  const ids: string[] = []
  for (let r = sel.range.r0; r <= sel.range.r1; r++) {
    const v = grid.value?.value(r, idc)
    if (typeof v === 'string') ids.push(v)
  }
  if (!ids.length) return
  if (!(await confirmDialog({ title: t('redis.table.deleteEntriesTitle', { n: ids.length }), message: ids.slice(0, 5).join('\n') + (ids.length > 5 ? '\n…' : ''), danger: true, okText: t('common.delete') }))) return
  if (!(await prodOK(ids.length))) return
  await apply(ids.map((id) => ({ op: 'xdel', args: { id } })))
}

async function doCreateGroup() {
  const m = groupModal.value
  if (!m || !m.name.trim()) return
  if (await apply([{ op: 'xgroup_create', args: { group: m.name.trim(), id: m.id.trim() || '$' } }])) groupModal.value = null
}

async function destroyGroup(name: string) {
  if (!(await confirmDialog({ title: t('redis.groups.destroyTitle', { name }), message: t('redis.groups.destroyHint'), danger: true, okText: t('common.delete') }))) return
  await apply([{ op: 'xgroup_destroy', args: { group: name } }])
}

function openConsole() {
  if (conn.value) openers.console(tabs, conn.value, db.value, { sql: readCommand(kind.value, key.value) })
}

async function copyName() { if (await copyText(key.value)) toast.success(t('common.copied')) }

// ---------- 显示 ----------

const typeLabel = computed(() => (info.value ? t('redis.kind.' + kind.value, { type: info.value.type }) : ''))
const ttlText = computed(() => {
  const s = info.value?.ttl
  if (s === undefined || s === null) return ''
  if (s < 0) return t('redis.key.noExpire')
  return `${s.toLocaleString()} s` + (s >= 60 ? ` (${shortDuration(s)})` : '')
})
const range = computed(() => {
  const n = result.value?.rows?.length || 0
  if (!n) return '0'
  return `${rowOffset.value + 1}–${rowOffset.value + n}`
})
const filterLabel = computed(() => (kind.value === 'hash' ? t('redis.table.filterField') : t('redis.table.filterMember')))
const orderOptions = computed(() => kind.value === 'stream'
  ? [{ value: 'asc', label: t('redis.table.idAsc') }, { value: 'desc', label: t('redis.table.idDesc') }]
  : [{ value: 'asc', label: t('redis.table.scoreAsc') }, { value: 'desc', label: t('redis.table.scoreDesc') }])
async function setOrder(v: string) {
  if (!(await confirmDiscard())) return
  sortDir.value = v
  load({ force: true })
}
function onFilterKey(e: KeyboardEvent) {
  if (e.key === 'Enter') { e.preventDefault(); load() }
}

onMounted(() => {
  if (conn.value) load({ force: true })
  else if (!conns.list.length && !conns.loading) conns.load()
  const stop = watch(conn, (c) => { if (c && !result.value && !loading.value) { load({ force: true }); stop() } })
  registerTabState(props.tab.id, () => ({
    kind: 'table', tab_id: props.tab.id, connection_id: conn.value?.id, db: db.value, table: key.value, where: where.value, order_by: orderBy(),
    offset: offset.value, total_loaded: result.value?.rows?.length || 0, has_more: !!result.value?.has_more, pending_changes: changes.value,
    columns: (result.value?.columns || []).map((c) => c.name),
    selection: grid.value?.selection(),
    visible_rows_sample: (result.value?.rows || []).slice(0, 30).map((r) => r.map((v) => plainText(v, 'NULL'))),
    error: error.value || undefined, model: 'keyvalue', key_type: info.value?.type, ttl: info.value?.ttl,
  }), {
    // 智能体修改当前视图：where 为字段 / 成员模式
    update: async (p: { where?: string; order_by?: string; scroll_to_row?: number }) => {
      if (changes.value > 0) throw new Error(t('table.pendingBlocked', { n: changes.value }))
      if (p.where !== undefined) where.value = p.where
      if (p.order_by !== undefined) sortDir.value = /desc/i.test(p.order_by) ? 'desc' : 'asc'
      await load({ force: true })
      if (p.scroll_to_row !== undefined) grid.value?.scrollToRow(p.scroll_to_row)
    },
    loaded: () => loadedOnce,
  })
})
onBeforeUnmount(() => unregisterTabState(props.tab.id))
watch([changes, editorDirty], ([n, d]) => tabs.update(props.tab.id, { dirty: n > 0 || d }))
</script>

<template>
  <div class="kv" :class="{ prod: conn?.env === 'prod' }">
    <div class="lm-toolbar head">
      <span v-if="info" class="lm-badge accent">{{ typeLabel }}</span>
      <span class="kname lm-mono lm-ellipsis" :title="key">{{ key }}</span>
      <IconBtn icon="copy" :size="14" :label="$t('explorer.copyName')" @click="copyName" />
      <template v-if="info">
        <span class="sep" />
        <button class="ttl" type="button" :disabled="!editable" :title="editable ? $t('redis.key.setTtl') : ''" @click="ttlModal = { value: info.ttl > 0 ? String(info.ttl) : '' }">
          <Icon name="clock" :size="13" /><span>{{ ttlText }}</span>
        </button>
        <span v-if="info.encoding" class="fact"><span class="lm-faint">{{ $t('redis.key.encoding') }}</span> {{ info.encoding }}</span>
        <span v-if="info.memory" class="fact"><span class="lm-faint">{{ $t('redis.key.memory') }}</span> {{ formatBytes(info.memory) }}</span>
        <span class="fact"><span class="lm-faint">{{ $t('redis.key.length') }}</span> {{ info.length.toLocaleString() }}</span>
      </template>
      <span class="lm-spacer" />
      <span v-if="conn?.env === 'prod'" class="lm-badge danger">{{ $t('explorer.env.prod') }}</span>
      <span v-if="result && !editable" class="lm-badge" :title="result.editable?.reason">{{ $t('table.readOnly') }}</span>
      <IconBtn icon="refresh" :label="$t('common.refresh')" :size="16" @click="load({ keep: true })" />
      <template v-if="editable">
        <IconBtn icon="edit" :label="$t('redis.key.rename')" :size="16" @click="renameModal = { value: key }" />
        <IconBtn icon="trash" :label="$t('redis.key.delete')" :size="16" @click="deleteKey" />
      </template>
      <IconBtn icon="download" :label="$t('table.export')" :size="16" @click="conn && openExport({ conn, database: db, table: key })" />
      <IconBtn v-if="editable && collection" icon="upload" :label="$t('table.import')" :size="16" @click="conn && openImport({ conn, database: db, table: key }).then(() => load({ force: true }))" />
      <IconBtn icon="terminal" :label="$t('table.openConsole')" :size="16" @click="openConsole" />
    </div>

    <div class="body">
      <div v-if="error" class="err"><Icon name="error" :size="16" /><span>{{ error }}</span></div>
      <div v-else-if="gone" class="state">
        <Icon name="key" :size="28" :stroke="1.3" />
        <p>{{ $t('redis.key.gone') }}</p>
        <Btn size="sm" @click="load({ force: true })">{{ $t('common.refresh') }}</Btn>
      </div>
      <template v-else-if="result && info">
        <StringEditor v-if="kind === 'string'" :value="result.rows?.[0]?.[0]" :editable="editable" :saving="submitting" :load-full="() => loadCell('value', {})"
          @save="saveString" @dirty="(d: boolean) => (editorDirty = d)" />
        <JsonDocEditor v-else-if="kind === 'json'" :value="result.rows?.[0]?.[0]" :editable="editable" :saving="submitting" :load-full="() => loadCell('json', {})"
          @save="saveJson" @dirty="(d: boolean) => (editorDirty = d)" />
        <template v-else-if="collection">
          <div class="lm-toolbar sub">
            <template v-if="gridEditable">
              <IconBtn icon="row-add" :label="$t('grid.addRow')" :size="16" @click="grid?.addRow()" />
              <IconBtn icon="row-remove" :label="$t('grid.deleteRows')" :size="16" @click="grid?.deleteSelected()" />
              <IconBtn icon="undo" :label="$t('table.revertAll')" :size="16" :disabled="!changes" @click="grid?.revertAll()" />
              <IconBtn icon="code" :label="$t('table.previewCmd')" :size="16" :disabled="!changes" @click="submitGrid(true)" />
              <Btn size="sm" :variant="changes ? 'primary' : 'secondary'" icon="check" :disabled="!changes" :loading="submitting" @click="submitGrid(false)">
                {{ $t('table.submit') }}<span v-if="changes" class="cnt">{{ changes }}</span>
              </Btn>
            </template>
            <template v-if="kind === 'list' && editable">
              <span class="sep" />
              <Btn size="sm" variant="ghost" icon="arrow-up" @click="pushModal = { head: true, value: '' }">{{ $t('redis.table.pushHead') }}</Btn>
              <Btn size="sm" variant="ghost" icon="arrow-down" @click="pushModal = { head: false, value: '' }">{{ $t('redis.table.pushTail') }}</Btn>
            </template>
            <template v-if="kind === 'stream' && editable">
              <Btn size="sm" variant="ghost" icon="plus" @click="entryModal = { id: '*', rows: [{ a: '', b: '' }] }">{{ $t('redis.table.addEntry') }}</Btn>
              <Btn size="sm" variant="ghost" icon="trash" @click="deleteEntries">{{ $t('redis.table.deleteEntries') }}</Btn>
            </template>
            <label v-if="supportsWhere" class="f">
              <span class="kw">{{ filterLabel }}</span>
              <input v-model="where" class="fi" spellcheck="false" :placeholder="$t('redis.table.filterPh')" @keydown="onFilterKey" />
              <span class="tip"><InfoTip :width="280" :text="$t('redis.table.filterHelp')" /></span>
            </label>
            <span v-else class="lm-spacer" />
            <Segmented v-if="supportsOrder" :model-value="sortDir" :options="orderOptions" @update:model-value="setOrder" />
            <IconBtn v-if="kind === 'stream'" icon="panel-right" :label="$t('redis.groups.title')" :size="16" :active="showGroups" @click="showGroups = !showGroups" />
          </div>
          <div class="gridwrap">
            <DataGrid ref="grid" :columns="result.columns || []" :rows="result.rows || []" :editable="gridEditable" :table="key" :key-cols="keyCols" :readonly-cols="kind === 'list' ? ['index'] : []"
              :row-offset="rowOffset" :load-full="loadFull" model="keyvalue" :sortable="false" @submit="submitGrid(false)" @changed="(n: number) => (changes = n)" />
            <StreamGroups v-if="kind === 'stream' && showGroups" :groups="groups" :editable="editable" @create="groupModal = { name: '', id: '$' }" @destroy="destroyGroup" />
          </div>
          <div class="status">
            <span>{{ range }}{{ result.has_more ? '+' : '' }} {{ $t('table.rows') }}</span>
            <span>· {{ result.duration_ms }} ms</span>
            <span v-if="changes" class="pending">· {{ $t('table.pending', { n: changes }) }}</span>
            <span class="lm-spacer" />
            <select v-model.number="limit" class="ps" :aria-label="$t('redis.table.pageSize')" @change="load()">
              <option :value="100">100</option><option :value="500">500</option><option :value="1000">1000</option><option :value="5000">5000</option>
            </select>
            <IconBtn icon="chevron-left" :label="$t('table.prev')" :size="15" :disabled="!canPrev" @click="page(-1)" />
            <IconBtn icon="chevron-right" :label="$t('table.next')" :size="15" :disabled="!result.has_more" @click="page(1)" />
          </div>
        </template>
        <div v-else class="state">
          <Icon name="key" :size="28" :stroke="1.3" />
          <p>{{ $t('redis.key.otherType', { type: info.type }) }}</p>
          <Btn size="sm" icon="terminal" @click="openConsole">{{ $t('table.openConsole') }}</Btn>
        </div>
      </template>
      <div v-if="loading" class="loading"><span class="spin" /></div>
    </div>

    <!-- TTL -->
    <Modal :open="!!ttlModal" :title="$t('redis.key.setTtl')" :width="380" @update:open="(v: boolean) => !v && (ttlModal = null)">
      <form v-if="ttlModal" @submit.prevent="setTtl(Number(ttlModal.value))">
        <TextField v-model="ttlModal.value" type="number" :label="$t('redis.key.ttlSeconds')" mono autofocus />
      </form>
      <template #footer>
        <Btn variant="ghost" icon="clock" :loading="submitting" @click="setTtl(-1)">{{ $t('redis.key.persist') }}</Btn>
        <span class="lm-spacer" />
        <Btn @click="ttlModal = null">{{ $t('common.cancel') }}</Btn>
        <Btn variant="primary" :loading="submitting" :disabled="!ttlModal?.value" @click="ttlModal && setTtl(Number(ttlModal.value))">{{ $t('common.apply') }}</Btn>
      </template>
    </Modal>

    <!-- 改名 -->
    <Modal :open="!!renameModal" :title="$t('redis.key.renameTitle')" :width="460" @update:open="(v: boolean) => !v && (renameModal = null)">
      <form v-if="renameModal" @submit.prevent="doRename">
        <TextField v-model="renameModal.value" :label="$t('redis.key.newName')" mono autofocus />
      </form>
      <template #footer>
        <Btn @click="renameModal = null">{{ $t('common.cancel') }}</Btn>
        <Btn variant="primary" :loading="submitting" :disabled="!renameModal?.value || renameModal.value === key" @click="doRename">{{ $t('redis.key.rename') }}</Btn>
      </template>
    </Modal>

    <!-- 列表插入首尾 -->
    <Modal :open="!!pushModal" :title="pushModal?.head ? $t('redis.table.pushHead') : $t('redis.table.pushTail')" :width="480" @update:open="(v: boolean) => !v && (pushModal = null)">
      <label v-if="pushModal" class="lm-field">
        <span class="lm-label">{{ $t('redis.table.element') }}</span>
        <textarea v-model="pushModal.value" class="lm-textarea lm-mono" rows="5" spellcheck="false" />
      </label>
      <template #footer>
        <Btn @click="pushModal = null">{{ $t('common.cancel') }}</Btn>
        <Btn variant="primary" :loading="submitting" @click="doPush">{{ $t('common.confirm') }}</Btn>
      </template>
    </Modal>

    <!-- Stream 添加条目 -->
    <Modal :open="!!entryModal" :title="$t('redis.table.addEntry')" :width="560" @update:open="(v: boolean) => !v && (entryModal = null)">
      <div v-if="entryModal" class="entry">
        <TextField v-model="entryModal.id" :label="$t('redis.table.entryId')" mono :placeholder="$t('redis.table.entryIdPh')" />
        <div class="pairs">
          <div v-for="(r, i) in entryModal.rows" :key="i" class="pair">
            <input v-model="r.a" class="lm-select lm-mono" :placeholder="$t('redis.table.field')" spellcheck="false" />
            <input v-model="r.b" class="lm-select lm-mono" :placeholder="$t('redis.table.value')" spellcheck="false" />
            <IconBtn icon="close" :size="14" :label="$t('common.delete')" :disabled="entryModal.rows.length < 2" @click="entryModal.rows.splice(i, 1)" />
          </div>
          <button type="button" class="addrow" @click="addEntryRow"><Icon name="plus" :size="13" />{{ $t('redis.table.addField') }}</button>
        </div>
      </div>
      <template #footer>
        <Btn @click="entryModal = null">{{ $t('common.cancel') }}</Btn>
        <Btn variant="primary" :loading="submitting" @click="doAddEntry">{{ $t('redis.table.addEntry') }}</Btn>
      </template>
    </Modal>

    <!-- 新建消费组 -->
    <Modal :open="!!groupModal" :title="$t('redis.groups.create')" :width="440" @update:open="(v: boolean) => !v && (groupModal = null)">
      <div v-if="groupModal" class="lm-form one">
        <TextField v-model="groupModal.name" :label="$t('redis.groups.name')" mono autofocus />
        <TextField v-model="groupModal.id" :label="$t('redis.groups.startId')" mono><template #label><InfoTip :width="260" :text="$t('redis.groups.startIdHelp')" /></template></TextField>
      </div>
      <template #footer>
        <Btn @click="groupModal = null">{{ $t('common.cancel') }}</Btn>
        <Btn variant="primary" :loading="submitting" :disabled="!groupModal?.name.trim()" @click="doCreateGroup">{{ $t('redis.groups.create') }}</Btn>
      </template>
    </Modal>

    <!-- 将执行的命令 -->
    <Modal :open="!!preview" :title="$t('table.previewCmd')" :width="720" @update:open="(v: boolean) => !v && (preview = null)">
      <p v-if="!previewAtomic && (preview || []).length > 1" class="warn-line"><Icon name="warning" :size="14" />{{ $t('table.nonAtomic') }}</p>
      <div class="pv"><SqlView :code="(preview || []).join('\n')" lang="redis" fill /></div>
      <template #footer>
        <Btn @click="preview = null">{{ $t('common.close') }}</Btn>
        <Btn variant="primary" :loading="submitting" @click="submitPreview">{{ $t('table.submit') }}</Btn>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.kv { flex: 1; display: flex; flex-direction: column; min-height: 0; }
.kv.prod { box-shadow: inset 0 2px 0 var(--danger); }
.head { gap: 6px; flex-wrap: nowrap; overflow: hidden; }
.kname { font-weight: 600; font-size: 13px; min-width: 40px; max-width: 40%; }
.ttl { display: inline-flex; align-items: center; gap: 4px; height: 24px; padding: 0 8px; border-radius: 12px; border: 1px solid var(--border); background: var(--bg); font-size: 12px; color: var(--text-2); white-space: nowrap; font-family: var(--font-mono); }
.ttl:not(:disabled):hover { border-color: var(--accent); color: var(--text); }
.ttl:disabled { cursor: default; }
.fact { font-size: 12px; white-space: nowrap; font-family: var(--font-mono); font-variant-numeric: tabular-nums; }
.fact .lm-faint { font-family: var(--font-ui); }
.body { flex: 1; min-height: 0; display: flex; flex-direction: column; position: relative; }
.sub { gap: 4px; border-bottom: 1px solid var(--border); }
.cnt { margin-left: 6px; background: rgba(255, 255, 255, .25); border-radius: 8px; padding: 0 6px; font-size: 11px; }
.f { flex: 1; display: flex; align-items: center; height: 28px; border: 1px solid var(--border-strong); border-radius: var(--radius-m); background: var(--bg); overflow: hidden; min-width: 120px; margin-left: 6px; }
.f:focus-within { border-color: var(--accent); box-shadow: 0 0 0 3px var(--accent-soft); }
.kw { font-size: 11.5px; color: var(--text-2); padding: 0 8px; white-space: nowrap; border-right: 1px solid var(--border); height: 100%; display: flex; align-items: center; background: var(--bg-soft); }
.fi { flex: 1; border: 0; outline: none; background: none; height: 100%; padding: 0 8px; font-family: var(--font-mono); font-size: 12.5px; min-width: 0; }
.tip { margin-right: 6px; }
.gridwrap { flex: 1; min-height: 0; display: flex; }
.status { height: 28px; flex: none; display: flex; align-items: center; gap: 6px; padding: 0 6px 0 12px; border-top: 1px solid var(--border); font-size: 12px; color: var(--text-2); background: var(--bg-soft); }
.pending { color: var(--warning); }
.ps { height: 22px; border: 1px solid var(--border); border-radius: 4px; background: var(--bg); font-size: 12px; }
.err { margin: 16px; padding: 12px 14px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); display: flex; gap: 8px; align-items: flex-start; font-size: 13px; white-space: pre-wrap; font-family: var(--font-mono); }
.state { flex: 1; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 10px; color: var(--text-3); padding: 24px; text-align: center; }
.state p { margin: 0; font-size: 13px; max-width: 420px; }
.loading { position: absolute; top: 8px; right: 12px; }
.spin { display: block; width: 16px; height: 16px; border-radius: 50%; border: 2px solid var(--accent); border-right-color: transparent; animation: spin .7s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
.entry { display: flex; flex-direction: column; gap: 14px; }
.pairs { display: flex; flex-direction: column; gap: 6px; }
.pair { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.4fr) 28px; gap: 6px; align-items: center; }
.addrow { display: inline-flex; align-items: center; gap: 4px; align-self: flex-start; height: 28px; padding: 0 10px; border: 1px dashed var(--border-strong); border-radius: var(--radius-m); background: none; font-size: 12.5px; color: var(--text-2); }
.addrow:hover { color: var(--accent); border-color: var(--accent); }
.one { grid-template-columns: 1fr; }
.pv { height: 360px; border: 1px solid var(--border); border-radius: var(--radius-m); overflow: hidden; }
.warn-line { display: flex; align-items: flex-start; gap: 6px; margin: 0 0 10px; font-size: 13px; color: var(--warning); line-height: 1.5; }
.warn-line .lm-icon { margin-top: 2px; flex: none; }
@media (max-width: 760px) {
  .gridwrap { flex-direction: column; }
  .fact { display: none; }
  .kname { max-width: 50%; }
}
</style>
