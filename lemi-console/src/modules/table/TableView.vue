<script setup lang="ts">
// 表格页：打开一张表的数据，WHERE / ORDER BY 筛选、翻页、像 Excel 一样编辑后一次提交。
// 非关系库（docs/drivers.md §5）：筛选与排序按数据模型解释（文档：过滤器 / 排序 JSON 与投影；搜索：Query DSL 或 query string），
// 响应里没有 TableInfo；有 cursor 时按 cursor 翻页；Redis 键视图在表格上方显示键信息；修改不在同一事务里时预览与报错都会标出。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import DataGrid from '@/modules/grid/DataGrid.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Btn from '@/components/ui/Btn.vue'
import Modal from '@/components/ui/Modal.vue'
import Icon from '@/components/icons/Icon.vue'
import SqlView from '@/components/code/SqlView.vue'
import type { Tab } from '@/modules/registry'
import { formatBytes, type Cell, type KeyInfo, type QueryResult, type TableInfo } from '@/lib/meta'
import { api } from '@/api/client'
import { useConns, openers } from '@/stores/conns'
import { useTabs } from '@/stores/tabs'
import { useToast } from '@/stores/toast'
import { useUI } from '@/stores/ui'
import { canWriteConn, dialectOf, hasCap, languageOf, modelOf } from '@/lib/dialect'
import { quoteIdent } from '@/lib/sql'
import { compactJSON } from '@/lib/cells'
import { confirmDialog } from '@/lib/confirm'
import { registerTabState, unregisterTabState } from '@/stores/tabstate'
import { errorText, i18n } from '@/i18n'
import { driverUI, languageFor } from '@/drivers'
import type { MenuItem } from '@/components/ui/Menu.vue'
import { mergeFilter, plainText } from '@/modules/grid/model'
import { openExport, openImport } from '@/modules/dataio/open'
import { openDesigner } from '@/modules/designer'
import { openDDL } from '@/modules/ddl'
import { openStructure } from '@/modules/structure'

const props = defineProps<{ tab: Tab; active: boolean }>()
const conns = useConns()
const tabs = useTabs()
const toast = useToast()
const ui = useUI()
const t = i18n.global.t

const conn = computed(() => conns.byId[props.tab.params.connectionId])
const dialect = computed(() => dialectOf(conn.value))
const db = computed<string>(() => props.tab.params.database)
const table = computed<string>(() => props.tab.params.table)
const catalog = computed<string>(() => props.tab.params.catalog || '')
/** relational | document | keyvalue | search */
const model = computed(() => modelOf(conn.value))
const relational = computed(() => model.value === 'relational')
const langId = computed(() => languageOf(conn.value))

const where = ref<string>(props.tab.params.where || '')
const orderBy = ref<string>(props.tab.params.orderBy || '')
/** 文档库的投影 JSON（只取哪些字段） */
const projection = ref<string>(props.tab.params.projection || '')
const sort = ref<{ col: string; dir: 'asc' | 'desc' } | null>(null)
const limit = ref<number>(props.tab.params.limit || 500)
const offset = ref(0)
/** 非关系库按 cursor 翻页：当前页的 cursor 与之前各页的 cursor（上一页时弹出） */
const cursor = ref('')
let cursorStack: string[] = []
const result = ref<QueryResult | null>(null)
const info = ref<TableInfo | null>(null)
const keyInfo = ref<KeyInfo | null>(null)
const loading = ref(false)
const error = ref('')
const changes = ref(0)
const total = ref<number | null>(null)
const counting = ref(false)
const submitting = ref(false)
const preview = ref<string[] | null>(null)
const previewAtomic = ref(true)
const grid = ref<InstanceType<typeof DataGrid>>()
const showFilters = ref(!ui.isMobile)
let loadSeq = 0
let loadedOnce: Promise<void> | null = null

const editable = computed(() => !!result.value?.editable?.ok)
const keyCols = computed(() => result.value?.editable?.key || info.value?.key || [])
const readonlyCols = computed(() => (info.value?.columns || []).filter((c) => c.generated).map((c) => c.name))
const nullable = computed(() => Object.fromEntries((info.value?.columns || []).map((c) => [c.name, c.nullable])))
const enums = computed(() => Object.fromEntries((info.value?.columns || []).filter((c) => c.kind === 'enum' && c.enum_values).map((c) => [c.name, c.enum_values!])))
/** 表头点排序生成的排序条件：关系库为 SQL，文档库为排序 JSON，搜索库为 字段:asc */
const sortText = computed(() => {
  const s = sort.value
  if (!s) return ''
  if (relational.value) return `${quoteIdent(s.col, dialect.value)} ${s.dir.toUpperCase()}`
  if (model.value === 'document') return JSON.stringify({ [s.col]: s.dir === 'asc' ? 1 : -1 })
  return `${s.col}:${s.dir}`
})
const effectiveOrder = computed(() => orderBy.value.trim() || sortText.value)
const hasFilters = computed(() => model.value !== 'keyvalue')
const canImport = computed(() => !!conn.value && canWriteConn(conn.value) && (relational.value ? info.value?.kind !== 'view' : model.value !== 'keyvalue'))

async function load(opts: { keepOffset?: boolean; force?: boolean } = {}) {
  if (!conn.value) return
  if (changes.value > 0 && !opts.force) {
    if (!(await confirmDialog({ title: t('table.discardTitle'), message: t('table.discardHint', { n: changes.value }), danger: true, okText: t('table.discard') }))) return
  }
  if (!opts.keepOffset) {
    offset.value = 0
    cursor.value = ''
    cursorStack = []
  }
  const seq = ++loadSeq
  loading.value = true
  error.value = ''
  const saved: Record<string, any> = { where: where.value, orderBy: orderBy.value, limit: limit.value }
  if (model.value === 'document') saved.projection = projection.value
  tabs.setParams(props.tab.id, saved)
  const p = (async () => {
    try {
      const body: Record<string, any> = { db: db.value, table: table.value, where: where.value, order_by: effectiveOrder.value, limit: limit.value, offset: offset.value }
      if (catalog.value) body.catalog = catalog.value
      if (!relational.value) {
        if (model.value === 'document' && projection.value.trim()) body.projection = projection.value
        if (cursor.value) body.cursor = cursor.value
      }
      const r = await api.post(`/connections/${conn.value!.id}/data/query`, body)
      if (seq !== loadSeq) return
      result.value = r.result
      info.value = r.table || null
      keyInfo.value = r.key_info || null
    } catch (e) {
      if (seq !== loadSeq) return
      error.value = errorText(e)
    } finally {
      if (seq === loadSeq) loading.value = false
    }
  })()
  loadedOnce = p
  await p
}

async function count() {
  counting.value = true
  try {
    const body: Record<string, any> = { db: db.value, table: table.value, where: where.value }
    if (catalog.value) body.catalog = catalog.value
    total.value = (await api.post(`/connections/${conn.value!.id}/data/count`, body)).count
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    counting.value = false
  }
}

async function apply(dry: boolean) {
  const list = grid.value?.buildChanges() || []
  if (!list.length) return
  if (!dry && conn.value?.env === 'prod') {
    if (!(await confirmDialog({ title: t('table.prodTitle'), message: t('table.prodHint', { n: list.length, name: conn.value.name }), danger: true, okText: t('table.submit') }))) return
  }
  submitting.value = true
  try {
    const body: Record<string, any> = { db: db.value, table: table.value, changes: list, dry_run: dry }
    if (catalog.value) body.catalog = catalog.value
    const r = await api.post(`/connections/${conn.value!.id}/data/apply`, body)
    // 关系库的变更集总在一个事务里；非关系库不能保证时 atomic = false
    const atomic = r.atomic !== false
    if (dry) {
      preview.value = r.statements
      previewAtomic.value = atomic
      return
    }
    if (r.failed_at >= 0) {
      if (!atomic && r.applied > 0) {
        // 前面几处已经生效、不会撤销：重新加载显示真实数据
        toast.error(t('table.applyFailedPartial', { n: r.failed_at + 1, applied: r.applied, err: r.error }))
        preview.value = null
        await load({ keepOffset: true, force: true })
      } else {
        toast.error(t(atomic ? 'table.applyFailed' : 'table.applyFailedNone', { n: r.failed_at + 1, err: r.error }))
      }
      return
    }
    preview.value = null
    toast.success(t('table.applied', { n: r.applied }))
    await load({ keepOffset: true, force: true })
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    submitting.value = false
  }
}

function revert() {
  grid.value?.revertAll()
}

function onSort(col: string, dir: 'asc' | 'desc' | null) {
  orderBy.value = ''
  sort.value = dir ? { col, dir } : null
  load()
}

function onFilter(cond: string) {
  where.value = mergeFilter(model.value, where.value, cond)
  load()
}

function page(dir: number) {
  if (!relational.value) {
    if (dir > 0 && result.value?.cursor) {
      cursorStack.push(cursor.value)
      cursor.value = result.value.cursor
    } else if (dir < 0) {
      cursor.value = cursorStack.pop() || ''
    }
  }
  offset.value = Math.max(0, offset.value + dir * limit.value)
  load({ keepOffset: true })
}

async function loadFull(r: number, c: number): Promise<Cell> {
  const col = result.value!.columns![c]
  const key: Record<string, any> = {}
  for (const k of keyCols.value) {
    const i = result.value!.columns!.findIndex((x) => (x.origin || x.name) === k)
    key[k] = grid.value?.value(r, i) ?? null
  }
  const body: Record<string, any> = { db: db.value, table: table.value, column: col.origin || col.name, key }
  if (catalog.value) body.catalog = catalog.value
  const v = await api.post(`/connections/${conn.value!.id}/data/cell`, body)
  return v.value
}

/** 驱动的行菜单（例如 ES 的整篇文档编辑），非关系库才有 */
function rowMenu(row: number): MenuItem[] {
  const r = result.value
  const hook = conn.value ? driverUI(conn.value.driver)?.rowMenu : undefined
  if (!hook || !r?.rows || row >= r.rows.length) return []
  const cells = Object.fromEntries((r.columns || []).map((c, i) => [c.name, r.rows![row][i]]))
  return hook({ conn: conn.value!, db: db.value, table: table.value, catalog: catalog.value || undefined, row: cells, keyCols: keyCols.value,
    editable: editable.value, reload: () => { load({ keepOffset: true }) } })
}

function openConsole() {
  const c = conn.value
  if (!c) return
  if (relational.value) {
    openers.console(tabs, c, db.value, { sql: `SELECT * FROM ${quoteIdent(table.value, dialect.value)}${where.value ? ' WHERE ' + where.value : ''};`, catalog: catalog.value })
    return
  }
  // 非关系库：驱动登记了查询模板就带上，否则打开空白控制台
  const tpl = languageFor(langId.value).browseTemplate
  openers.console(tabs, c, db.value, { catalog: catalog.value, sql: tpl ? tpl(table.value, where.value) : '' })
}

const range = computed(() => {
  const n = result.value?.rows?.length || 0
  if (!n) return '0'
  return `${offset.value + 1}–${offset.value + n}`
})

/** 筛选输入框的标签与占位（按数据模型；示例里的花括号不能写进词条，作为参数传入） */
const filterUI = computed(() => {
  switch (model.value) {
    case 'document': return { where: t('table.kw.filter'), order: t('table.kw.sort'), wherePh: t('table.examplePh', { example: '{"age": {"$gt": 18}}' }), orderPh: t('table.exampleShort', { example: '{"age": -1}' }) }
    case 'search': return { where: t('table.kw.query'), order: t('table.kw.sort'), wherePh: t('table.esWherePh', { example: 'status:paid AND amount:>100' }), orderPh: t('table.exampleShort', { example: 'created_at:desc' }) }
  }
  return { where: 'WHERE', order: 'ORDER BY', wherePh: t('table.wherePh'), orderPh: '' }
})
const projectionPh = computed(() => t('table.exampleShort', { example: '{"name": 1, "age": 1}' }))

/** 键信息条（Redis 键视图） */
const keyFacts = computed(() => {
  const k = keyInfo.value
  if (!k) return [] as [string, string][]
  const out: [string, string][] = [[t('table.key.ttl'), k.ttl < 0 ? t('table.key.noExpire') : t('table.key.seconds', { n: k.ttl })]]
  if (k.encoding) out.push([t('table.key.encoding'), k.encoding])
  if (k.memory) out.push([t('table.key.memory'), formatBytes(k.memory)])
  out.push([t('table.key.length'), String(k.length)])
  for (const [n, v] of Object.entries(k.extra || {})) out.push([n, typeof v === 'string' ? v : compactJSON(v, 120)])
  return out
})

onMounted(() => {
  // 刷新后恢复的标签：连接列表可能还没取回来，取回后再加载
  if (conn.value) load({ force: true })
  else if (!conns.list.length && !conns.loading) conns.load()
  const stop = watch(conn, (c) => { if (c && !result.value && !loading.value) { load({ force: true }); stop() } })
  registerTabState(props.tab.id, () => ({
    kind: 'table', tab_id: props.tab.id, connection_id: conn.value?.id, db: db.value, table: table.value, where: where.value, order_by: effectiveOrder.value,
    offset: offset.value, total_loaded: result.value?.rows?.length || 0, has_more: !!result.value?.has_more, pending_changes: changes.value,
    columns: (result.value?.columns || []).map((c) => c.name),
    selection: grid.value?.selection(),
    visible_rows_sample: (result.value?.rows || []).slice(0, 30).map((r) => r.map((v) => plainText(v, 'NULL'))),
    error: error.value || undefined,
    ...(relational.value ? {} : { model: model.value, catalog: catalog.value || undefined }),
  }), {
    // 智能体修改当前视图：更新条件后重新加载，等加载完成
    update: async (p: { where?: string; order_by?: string; scroll_to_row?: number }) => {
      if (changes.value > 0) throw new Error(t('table.pendingBlocked', { n: changes.value }))
      if (p.where !== undefined) where.value = p.where
      if (p.order_by !== undefined) { orderBy.value = p.order_by; sort.value = null }
      await load({ force: true })
      if (p.scroll_to_row !== undefined) grid.value?.scrollToRow(p.scroll_to_row)
    },
    loaded: () => loadedOnce,
  })
})
onBeforeUnmount(() => unregisterTabState(props.tab.id))

// 外部（智能体、对象树）改了标签参数时重新加载
watch(() => [props.tab.params.where, props.tab.params.orderBy], ([w, o]) => {
  if ((w ?? '') !== where.value || (o ?? '') !== orderBy.value) {
    where.value = w || ''
    orderBy.value = o || ''
    load({ force: true })
  }
})
watch(changes, (n) => tabs.update(props.tab.id, { dirty: n > 0 }))

function onFilterKey(e: KeyboardEvent) {
  if (e.key === 'Enter') { e.preventDefault(); load() }
}
</script>

<template>
  <div class="tv" :class="{ prod: conn?.env === 'prod' }">
    <div class="lm-toolbar bar">
      <IconBtn icon="refresh" :label="$t('common.refresh')" :size="16" @click="load({ keepOffset: true })" />
      <template v-if="editable">
        <span class="sep" />
        <IconBtn icon="row-add" :label="$t('grid.addRow')" :size="16" @click="grid?.addRow()" />
        <IconBtn icon="row-remove" :label="$t('grid.deleteRows')" :size="16" @click="grid?.deleteSelected()" />
        <IconBtn icon="undo" :label="$t('table.revertAll')" :size="16" :disabled="!changes" @click="revert" />
        <IconBtn icon="code" :label="relational ? $t('table.previewSQL') : $t('table.previewCmd')" :size="16" :disabled="!changes" @click="apply(true)" />
        <Btn size="sm" :variant="changes ? 'primary' : 'secondary'" icon="check" :disabled="!changes" :loading="submitting" @click="apply(false)">
          {{ $t('table.submit') }}<span v-if="changes" class="cnt">{{ changes }}</span>
        </Btn>
      </template>
      <template v-if="hasFilters">
        <span class="sep" />
        <IconBtn icon="filter" :label="$t('table.filters')" :size="16" :active="showFilters" class="m-only" @click="showFilters = !showFilters" />
      </template>
      <span class="lm-spacer" />
      <span v-if="conn?.env === 'prod'" class="lm-badge danger">{{ $t('explorer.env.prod') }}</span>
      <span v-if="result && !editable" class="lm-badge" :title="result.editable?.reason">{{ $t('table.readOnly') }}</span>
      <IconBtn icon="download" :label="$t('table.export')" :size="16" @click="conn && openExport({ conn, database: db, table, where, orderBy: effectiveOrder, catalog, projection: model === 'document' ? projection : '' })" />
      <IconBtn v-if="canImport" icon="upload" :label="$t('table.import')" :size="16" @click="conn && openImport({ conn, database: db, table, catalog }).then(() => load({ force: true }))" />
      <template v-if="relational">
        <IconBtn v-if="conn && hasCap(conn, 'ddl') && info?.kind !== 'view'" icon="columns" :label="$t('table.design')" :size="16" @click="conn && openDesigner(conn, db, table)" />
        <IconBtn icon="code" :label="$t('table.ddl')" :size="16" @click="conn && openDDL(conn, db, info?.kind === 'view' ? 'view' : 'table', table)" />
      </template>
      <IconBtn v-else icon="columns" :label="$t('structure.title')" :size="16" @click="conn && openStructure(conn, { database: db, name: table, catalog })" />
      <IconBtn icon="terminal" :label="$t('table.openConsole')" :size="16" @click="openConsole" />
    </div>
    <div v-if="hasFilters" v-show="showFilters" class="filters">
      <label class="f"><span class="kw">{{ filterUI.where }}</span><input v-model="where" class="fi" spellcheck="false" :placeholder="filterUI.wherePh" @keydown="onFilterKey" /></label>
      <label class="f"><span class="kw">{{ filterUI.order }}</span><input v-model="orderBy" class="fi" spellcheck="false" :placeholder="sort ? (relational ? `${sort.col} ${sort.dir.toUpperCase()}` : sortText) : filterUI.orderPh" @keydown="onFilterKey" /></label>
      <label v-if="model === 'document'" class="f"><span class="kw">{{ $t('table.kw.projection') }}</span><input v-model="projection" class="fi" spellcheck="false" :placeholder="projectionPh" @keydown="onFilterKey" /></label>
    </div>
    <div v-if="keyInfo" class="keybar">
      <span class="lm-badge accent">{{ keyInfo.type }}</span>
      <span v-for="[k, v] in keyFacts" :key="k" class="fact"><span class="lm-faint">{{ k }}</span> {{ v }}</span>
    </div>
    <div class="body">
      <div v-if="error" class="err"><Icon name="error" :size="16" /><span>{{ error }}</span></div>
      <DataGrid v-else-if="result" ref="grid" :columns="result.columns || []" :rows="result.rows || []" :editable="editable" :dialect="dialect" :table="table"
        :key-cols="keyCols" :readonly-cols="readonlyCols" :nullable="nullable" :enums="enums" :sort="sort" :row-offset="offset" :load-full="loadFull"
        :model="model" :sortable="model !== 'keyvalue'" :extra-menu="relational ? undefined : rowMenu"
        @sort="onSort" @filter="onFilter" @submit="apply(false)" @changed="(n: number) => (changes = n)" />
      <div v-if="loading" class="loading"><span class="spin" /></div>
    </div>
    <div class="status">
      <span>{{ range }}{{ result?.has_more ? '+' : '' }} {{ $t('table.rows') }}</span>
      <template v-if="model !== 'keyvalue'">
        <span v-if="total !== null">· {{ $t('table.total', { n: total }) }}</span>
        <button v-else class="link" :disabled="counting" @click="count">{{ counting ? $t('common.loading') : $t('table.count') }}</button>
      </template>
      <span v-if="result">· {{ result.duration_ms }} ms</span>
      <span v-if="changes" class="pending">· {{ $t('table.pending', { n: changes }) }}</span>
      <span v-if="result && !editable && result.editable?.reason" class="lm-faint lm-ellipsis reason">· {{ result.editable.reason }}</span>
      <span class="lm-spacer" />
      <select v-model.number="limit" class="ps" @change="load()">
        <option :value="100">100</option><option :value="500">500</option><option :value="1000">1000</option><option :value="5000">5000</option>
      </select>
      <IconBtn icon="chevron-left" :label="$t('table.prev')" :size="15" :disabled="offset === 0" @click="page(-1)" />
      <IconBtn icon="chevron-right" :label="$t('table.next')" :size="15" :disabled="!result?.has_more" @click="page(1)" />
    </div>
    <Modal :open="!!preview" :title="relational ? $t('table.previewSQL') : $t('table.previewCmd')" :width="720" @update:open="(v: boolean) => !v && (preview = null)">
      <p v-if="!previewAtomic && (preview || []).length > 1" class="warn-line"><Icon name="warning" :size="14" />{{ $t('table.nonAtomic') }}</p>
      <div class="pv">
        <SqlView v-if="relational" :code="(preview || []).join('\n')" :dialect="dialect" fill />
        <SqlView v-else :code="(preview || []).join('\n')" :lang="langId" fill />
      </div>
      <template #footer>
        <Btn @click="preview = null">{{ $t('common.close') }}</Btn>
        <Btn variant="primary" :loading="submitting" @click="apply(false)">{{ $t('table.submit') }}</Btn>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.tv { flex: 1; display: flex; flex-direction: column; min-height: 0; }
.tv.prod { box-shadow: inset 0 2px 0 var(--danger); }
.bar { gap: 2px; }
.cnt { margin-left: 6px; background: rgba(255, 255, 255, .25); border-radius: 8px; padding: 0 6px; font-size: 11px; }
.filters { display: flex; gap: 8px; padding: 6px 8px; border-bottom: 1px solid var(--border); background: var(--bg-soft); }
.f { flex: 1; display: flex; align-items: center; height: 28px; border: 1px solid var(--border-strong); border-radius: var(--radius-m); background: var(--bg); overflow: hidden; min-width: 0; }
.f:focus-within { border-color: var(--accent); box-shadow: 0 0 0 3px var(--accent-soft); }
.kw { font-family: var(--font-mono); font-size: 11px; color: var(--cm-kw); padding: 0 8px; font-weight: 600; white-space: nowrap; border-right: 1px solid var(--border); height: 100%; display: flex; align-items: center; background: var(--bg-soft); }
.fi { flex: 1; border: 0; outline: none; background: none; height: 100%; padding: 0 8px; font-family: var(--font-mono); font-size: 12.5px; min-width: 0; }
.keybar { flex: none; display: flex; align-items: center; gap: 6px 14px; flex-wrap: wrap; padding: 6px 12px; border-bottom: 1px solid var(--border); background: var(--bg-soft); font-size: 12px; }
.fact { white-space: nowrap; font-variant-numeric: tabular-nums; font-family: var(--font-mono); }
.fact .lm-faint { font-family: var(--font-ui); }
.body { flex: 1; min-height: 0; display: flex; flex-direction: column; position: relative; }
.err { margin: 16px; padding: 12px 14px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); display: flex; gap: 8px; align-items: flex-start; font-size: 13px; white-space: pre-wrap; font-family: var(--font-mono); }
.loading { position: absolute; top: 8px; right: 12px; }
.spin { display: block; width: 16px; height: 16px; border-radius: 50%; border: 2px solid var(--accent); border-right-color: transparent; animation: spin .7s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
.status { height: 28px; flex: none; display: flex; align-items: center; gap: 6px; padding: 0 6px 0 12px; border-top: 1px solid var(--border); font-size: 12px; color: var(--text-2); background: var(--bg-soft); }
.pending { color: var(--warning); }
.reason { max-width: 40%; }
.link { border: 0; background: none; color: var(--accent); padding: 0; font-size: 12px; }
.ps { height: 22px; border: 1px solid var(--border); border-radius: 4px; background: var(--bg); font-size: 12px; }
.pv { height: 360px; border: 1px solid var(--border); border-radius: var(--radius-m); overflow: hidden; }
.warn-line { display: flex; align-items: flex-start; gap: 6px; margin: 0 0 10px; font-size: 13px; color: var(--warning); line-height: 1.5; }
.warn-line .lm-icon { margin-top: 2px; flex: none; }
.m-only { display: none; }
@media (max-width: 760px) {
  .m-only { display: flex; }
  .filters { flex-direction: column; }
  .reason { display: none; }
}
</style>
