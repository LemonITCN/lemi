<script setup lang="ts">
// 查询控制台：CodeMirror 编辑器 + 服务端会话（手动事务、取消、续取）+ 多结果标签，结果用 DataGrid 显示（单表带主键时可直接改）。
// 编辑器语言、语句切分、格式化按连接驱动的查询语言从 src/drivers 取（sql:mysql、sql:sqlite、mongo、redis、es…）；
// 事务与执行计划按驱动描述的 console 能力显示；结果另有 doc（JSON 查看器）与 text（等宽文本），文档类结果可切换「表格 / JSON / 树」。
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { EditorView, keymap, placeholder as cmPlaceholder } from '@codemirror/view'
import { EditorState, Compartment, Prec } from '@codemirror/state'
import DataGrid from '@/modules/grid/DataGrid.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Btn from '@/components/ui/Btn.vue'
import Icon from '@/components/icons/Icon.vue'
import Modal from '@/components/ui/Modal.vue'
import Segmented from '@/components/ui/Segmented.vue'
import JsonView from '@/components/json/JsonView.vue'
import JsonTree from '@/components/json/JsonTree.vue'
import type { MenuItem } from '@/components/ui/Menu.vue'
import type { Tab } from '@/modules/registry'
import type { QueryResult } from '@/lib/meta'
import { fetchCompletion } from '@/lib/meta'
import { editorBasics } from '@/lib/cm'
import { dialectOf, hasCatalogs, isRelational, languageOf, modelOf } from '@/lib/dialect'
import { cellsToDoc, compactJSON, rowsToDocs } from '@/lib/cells'
import { dbDisplayName, driverUI, languageFor } from '@/drivers'
import { api, ApiError } from '@/api/client'
import { useConns } from '@/stores/conns'
import { useTabs } from '@/stores/tabs'
import { useToast } from '@/stores/toast'
import { useUI } from '@/stores/ui'
import { confirmDialog } from '@/lib/confirm'
import { registerTabState, unregisterTabState } from '@/stores/tabstate'
import { errorText, i18n, isZh } from '@/i18n'
import { plainText } from '@/modules/grid/model'
import ExplainTree from '@/components/code/ExplainTree.vue'
import { openExport } from '@/modules/dataio/open'

const props = defineProps<{ tab: Tab; active: boolean }>()
const conns = useConns()
const tabs = useTabs()
const toast = useToast()
const ui = useUI()
const t = i18n.global.t

const conn = computed(() => conns.byId[props.tab.params.connectionId])
const dialect = computed(() => dialectOf(conn.value))
const relational = computed(() => isRelational(conn.value))
const catalog = computed<string>(() => props.tab.params.catalog || '')
const database = ref<string>(props.tab.params.database || '')
const dbList = ref<string[]>([])
/** 有 catalog 层（PostgreSQL）且连接设置了「显示全部数据库」时可以切换数据库：换数据库要换一个会话 */
const catList = ref<string[]>([])
const sid = ref('')
/** 会话返回的查询语言（与驱动描述一致，以会话为准） */
const sessionLang = ref('')
const langId = computed(() => sessionLang.value || languageOf(conn.value))
const lang = computed(() => languageFor(langId.value))
/** 驱动描述里的控制台能力；还没取到驱动描述时按 SQL 控制台处理 */
const consoleInfo = computed(() => (conn.value ? conns.driver(conn.value.driver)?.console : undefined))
const showExplain = computed(() => consoleInfo.value ? consoleInfo.value.explain : true)
const showTx = computed(() => consoleInfo.value ? consoleInfo.value.transactions : true)
const readOnly = ref(false)
const inTx = ref(false)
const running = ref(false)
const results = shallowRef<QueryResult[]>([])
const activeResult = ref(0)
const explain = ref<{ format: string; result: QueryResult } | null>(null)
const editorHost = ref<HTMLDivElement>()
const splitH = ref<number>(props.tab.params.splitH || 0.5)
const gridRef = ref<InstanceType<typeof DataGrid>>()
const changes = ref(0)
/** 文档类结果的视图：表格 / JSON / 树 */
const docView = ref<string>(props.tab.params.docView || lang.value.docView || 'table')
// 标签页没记住视图时按语言的默认视图（例如 MongoDB 默认 JSON）；连接的驱动描述可能稍后才取到
if (!props.tab.params.docView) {
  const stop = watch(() => lang.value.docView, (v) => { if (v) docView.value = v; stop() })
}
const docModal = ref<{ value: unknown } | null>(null)
let view: EditorView | null = null
const langConf = new Compartment()
const placeholderConf = new Compartment()

// ---------- 会话 ----------
async function openSession() {
  if (!conn.value) return
  const body: Record<string, any> = { db: database.value }
  if (catalog.value) body.catalog = catalog.value
  const r = await api.post(`/connections/${conn.value.id}/sessions`, body)
  sid.value = r.id
  readOnly.value = r.read_only
  inTx.value = false
  if (r.language) sessionLang.value = r.language
  if (r.database && !database.value) {
    database.value = r.database
    loadCompletion() // 补全按会话所在的库取（ES 的库固定为 _）
  }
}

async function withSession<T>(fn: () => Promise<T>): Promise<T> {
  if (!sid.value) await openSession()
  try {
    return await fn()
  } catch (e) {
    if (e instanceof ApiError && e.code === 'session_gone') {
      if (inTx.value) toast.error(t('console.txLost'))
      await openSession()
      return await fn()
    }
    throw e
  }
}

// ---------- 执行 ----------
function currentSQL(all: boolean): string {
  if (!view) return ''
  const st = view.state
  const sel = st.selection.main
  if (!all && !sel.empty) return st.sliceDoc(sel.from, sel.to)
  const doc = st.doc.toString()
  if (all) return doc
  return lang.value.statementAt(doc, sel.head)?.text || ''
}

async function run(all = false, sqlOverride?: string) {
  const sql = sqlOverride ?? currentSQL(all)
  if (!sql.trim() || running.value) return
  // 生产库的危险语句确认只对 SQL 做
  if (lang.value.sql && conn.value?.env === 'prod') {
    const stmts = lang.value.split(sql)
    const dangerous = stmts.some((s) => /^\s*(drop|truncate)\b/i.test(s.text) || /^\s*(update|delete)\b(?![\s\S]*\bwhere\b)/i.test(s.text))
    if (dangerous && !(await confirmDialog({ title: t('console.prodDanger'), message: t('console.prodDangerHint', { name: conn.value.name }), danger: true, okText: t('console.runAnyway') }))) return
  }
  // 语言登记了需要确认的语句（例如 ES 删除索引）：任何环境都先确认
  const danger = lang.value.danger
  if (danger) {
    const reasons = [...new Set(lang.value.split(sql).map((s) => danger(s.text)).filter(Boolean))]
    if (reasons.length && !(await confirmDialog({ title: t('console.dangerTitle'), message: t('console.dangerHint', { name: conn.value?.name || '', reasons: reasons.join(isZh() ? '；' : '; ') }), danger: true, okText: t('console.runAnyway') }))) return
  }
  running.value = true
  explain.value = null
  try {
    const r = await withSession(() => api.post(`/sessions/${sid.value}/execute`, { text: sql, max_rows: 500 }))
    results.value = r.results
    inTx.value = r.in_tx
    if (r.database) database.value = r.database
    activeResult.value = Math.max(0, r.results.findIndex((x: QueryResult) => x.kind === 'rows' || x.kind === 'error' || x.kind === 'doc' || x.kind === 'text'))
    if (activeResult.value < 0) activeResult.value = 0
  } catch (e) {
    results.value = [{ statement: sql, kind: 'error', error: errorText(e), affected: 0, duration_ms: 0 }]
    activeResult.value = 0
  } finally {
    running.value = false
  }
  return results.value
}

async function cancel() {
  if (!sid.value) return
  try { await api.post(`/sessions/${sid.value}/cancel`) } catch (e) { toast.error(errorText(e)) }
}

async function fetchMore() {
  const r = results.value[activeResult.value]
  if (!r?.has_more) return
  try {
    const m = await withSession(() => api.post(`/sessions/${sid.value}/fetch`, { n: 1000 }))
    const next = { ...r, rows: [...(r.rows || []), ...m.rows], has_more: m.has_more }
    const list = [...results.value]
    list[activeResult.value] = next
    results.value = list
  } catch (e) { toast.error(errorText(e)) }
}

async function doExplain() {
  const sql = currentSQL(false)
  if (!sql.trim()) return
  try {
    explain.value = await withSession(() => api.post(`/sessions/${sid.value}/explain`, { text: sql }))
  } catch (e) { toast.error(errorText(e)) }
}

/** 非 SQL 语言的执行计划（JSON）用 JSON 查看器显示 */
const explainJSON = computed(() => {
  const e = explain.value
  if (!e || lang.value.sql || e.format !== 'json') return undefined
  const raw = e.result?.rows?.[0]?.[0]
  if (typeof raw !== 'string') return e.result?.doc ?? undefined
  try { return JSON.parse(raw) } catch { return undefined }
})

async function tx(stmt: 'BEGIN' | 'COMMIT' | 'ROLLBACK') { await run(false, stmt) }

/** 换数据库（catalog）：结束当前会话（未提交的事务先确认），之后的语句在新数据库的会话里执行。 */
async function switchCatalog(cat: string) {
  if (cat === catalog.value) return
  if (inTx.value && !(await confirmDialog({ title: t('console.switchCatalogTitle'), message: t('console.switchCatalogHint'), danger: true, okText: t('common.confirm') }))) {
    return
  }
  if (sid.value) api.del(`/sessions/${sid.value}`).catch(() => {})
  sid.value = ''
  inTx.value = false
  database.value = ''
  tabs.setParams(props.tab.id, { catalog: cat, database: '' })
  tabs.update(props.tab.id, { title: `${conn.value?.name}${cat ? ' · ' + cat : ''}` })
  try { await loadDbList() } catch (e) { toast.error(errorText(e)) }
  loadCompletion()
}

async function useDB(db: string) {
  database.value = db
  tabs.setParams(props.tab.id, { database: db })
  tabs.update(props.tab.id, { title: `${conn.value?.name}${db ? ' · ' + (catalog.value ? catalog.value + '.' : '') + db : ''}` })
  if (sid.value) {
    try { await api.post(`/sessions/${sid.value}/use`, { db }) } catch (e) { toast.error(errorText(e)) }
  }
  loadCompletion()
}

async function doFormat() {
  const f = lang.value.format
  if (!view || !f) return
  const sel = view.state.selection.main
  const from = sel.empty ? 0 : sel.from
  const to = sel.empty ? view.state.doc.length : sel.to
  const before = view.state.doc.toString()
  try {
    const out = await f(view.state.sliceDoc(from, to))
    // 格式化是异步的：期间文本被改了就不覆盖
    if (view.state.doc.toString() !== before) return
    view.dispatch({ changes: { from, to, insert: out } })
  } catch (e: any) { toast.error(t('console.formatFailed') + e.message) }
}

async function submitResult() {
  const r = results.value[activeResult.value]
  const list = gridRef.value?.buildChanges() || []
  if (!r?.editable?.ok || !list.length) return
  try {
    const body: Record<string, any> = { db: r.editable.db, table: r.editable.table, changes: list, session: sid.value }
    if (catalog.value) body.catalog = catalog.value
    const a = await api.post(`/connections/${conn.value!.id}/data/apply`, body)
    if (a.failed_at >= 0) {
      const atomic = a.atomic !== false
      if (!atomic && a.applied > 0) {
        toast.error(t('table.applyFailedPartial', { n: a.failed_at + 1, applied: a.applied, err: a.error }))
        await run(false, r.statement)
      } else {
        toast.error(t(atomic ? 'table.applyFailed' : 'table.applyFailedNone', { n: a.failed_at + 1, err: a.error }))
      }
      return
    }
    toast.success(t('table.applied', { n: a.applied }))
    await run(false, r.statement)
  } catch (e) { toast.error(errorText(e)) }
}

// ---------- 文档结果 ----------

/** 结果是文档时（model = document）可切换表格 / JSON / 树 */
const isDocRows = computed(() => cur.value?.kind === 'rows' && cur.value.model === 'document')
const docs = computed(() => (isDocRows.value && docView.value !== 'table' ? rowsToDocs(cur.value!.columns || [], cur.value!.rows || []) : []))
const docsText = computed(() => (docView.value === 'json' ? JSON.stringify(docs.value, null, 2) : ''))
const gridModel = computed(() => cur.value?.model || (relational.value ? 'relational' : modelOf(conn.value)))
watch(docView, (v) => tabs.setParams(props.tab.id, { docView: v }))

/** 整篇文档（服务端只认当前结果集，也就是最后一个返回行的结果） */
const lastRowsResult = computed(() => {
  for (let i = results.value.length - 1; i >= 0; i--) if (results.value[i].kind === 'rows') return i
  return -1
})
function docMenu(row: number): MenuItem[] {
  const items: MenuItem[] = []
  if (isDocRows.value && activeResult.value === lastRowsResult.value) items.push({ label: t('console.viewDocument'), icon: 'code', run: () => showDocument(row) })
  // 驱动的行菜单（例如 ES 的整篇文档编辑）
  const r = cur.value
  const hook = conn.value ? driverUI(conn.value.driver)?.rowMenu : undefined
  if (hook && r?.kind === 'rows' && r.rows && row < r.rows.length) {
    const cells = Object.fromEntries((r.columns || []).map((c, i) => [c.name, r.rows![row][i]]))
    items.push(...hook({ conn: conn.value!, db: r.editable?.db || database.value, table: r.editable?.table || '', catalog: catalog.value || undefined, row: cells,
      keyCols: r.editable?.key || [], editable: !!r.editable?.ok && !readOnly.value, reload: () => { run(false, r.statement) } }))
  }
  return items
}
async function showDocument(row: number) {
  try {
    const r = await withSession(() => api.get(`/sessions/${sid.value}/document?row=${row}`))
    docModal.value = { value: cellsToDoc(r.document) }
  } catch (e) { toast.error(errorText(e)) }
}

// ---------- 编辑器 ----------
let saveTimer: any
function placeholderText() {
  if (lang.value.sql) return t('console.placeholder')
  const ex = consoleInfo.value?.example || lang.value.example || ''
  return ex ? t('console.placeholderOther', { example: ex }) : t('console.placeholderPlain')
}

async function loadCompletion() {
  if (!conn.value || !view) return
  try {
    const db = database.value || (dialect.value === 'sqlite' && relational.value ? 'main' : '')
    const schema = db ? await fetchCompletion(conn.value.id, db, false, catalog.value) : {}
    view.dispatch({ effects: langConf.reconfigure(lang.value.extension(schema)) })
  } catch {}
}

/** 数据库下拉：关系库取 /databases（PostgreSQL 是当前 catalog 里的模式），其他按对象树根层的库 */
async function loadDbList() {
  const c = conn.value
  if (!c) return
  if (relational.value) {
    const list = await conns.loadDatabases(c.id, false, catalog.value)
    dbList.value = list.map((d) => d.name)
    if (!database.value && dialect.value === 'sqlite') database.value = 'main'
    if (hasCatalogs(c) && c.params?.show_all_databases) {
      try {
        const root = await conns.loadNav(c.id, { path: [], catalog: '' })
        catList.value = root.nodes.filter((n) => n.kind === 'catalog').map((n) => n.ref?.catalog || n.name)
      } catch { catList.value = [] }
    }
    return
  }
  const lv = await conns.loadNav(c.id, { path: [], catalog: catalog.value })
  dbList.value = lv.nodes.filter((n) => n.kind === 'database').map((n) => n.ref?.db || n.name)
}

// 驱动描述或会话晚到时（刷新后恢复的标签）换成对应的语言
watch(langId, () => {
  if (!view) return
  view.dispatch({ effects: [langConf.reconfigure(lang.value.extension()), placeholderConf.reconfigure(cmPlaceholder(placeholderText()))] })
  loadCompletion()
})

onMounted(async () => {
  view = new EditorView({
    parent: editorHost.value!,
    state: EditorState.create({
      doc: props.tab.params.sql || '',
      extensions: [
        Prec.highest(keymap.of([
          { key: 'Mod-Enter', run: () => { run(false); return true } },
          { key: 'Shift-Mod-Enter', run: () => { run(true); return true } },
          { key: 'Mod-Shift-f', run: () => { if (!lang.value.format) return false; doFormat(); return true } },
        ])),
        editorBasics(),
        placeholderConf.of(cmPlaceholder(placeholderText())),
        langConf.of(lang.value.extension()),
        EditorView.updateListener.of((u) => {
          if (!u.docChanged) return
          clearTimeout(saveTimer)
          saveTimer = setTimeout(() => tabs.setParams(props.tab.id, { sql: u.state.doc.toString() }), 400)
        }),
      ],
    }),
  })
  if (!conns.list.length && !conns.loading) await conns.load()
  if (conn.value) {
    try { await loadDbList() } catch {}
    loadCompletion()
    try { await openSession() } catch (e) { toast.error(errorText(e)) }
  }
  // 由对象树「在控制台打开」或智能体带来的 SQL：自动执行
  if (props.tab.params.autorun) {
    tabs.setParams(props.tab.id, { autorun: false })
    run(true)
  }
  registerTabState(props.tab.id, () => ({
    kind: 'console', tab_id: props.tab.id, connection_id: conn.value?.id, db: database.value, sql: view?.state.doc.toString() || '', in_tx: inTx.value,
    ...(relational.value ? {} : { language: langId.value, catalog: catalog.value || undefined }),
    results: results.value.map((r) => ({ kind: r.kind, statement: r.statement, columns: r.columns?.map((c) => c.name), rows_loaded: r.rows?.length || 0, affected: r.affected, error: r.error, duration_ms: r.duration_ms,
      sample: (r.rows || []).slice(0, 20).map((row) => row.map((v) => plainText(v, 'NULL'))),
      ...(r.kind === 'text' ? { text: r.text } : {}), ...(r.kind === 'doc' ? { doc: compactJSON(r.doc, 4000) } : {}) })),
    selection: gridRef.value?.selection(),
  }), {
    run: async (sql: string) => {
      if (view) view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: sql } })
      return run(true, sql)
    },
  })
})

onBeforeUnmount(() => {
  clearTimeout(saveTimer)
  if (view) tabs.setParams(props.tab.id, { sql: view.state.doc.toString() })
  view?.destroy()
  unregisterTabState(props.tab.id)
  if (sid.value) api.del(`/sessions/${sid.value}`).catch(() => {})
})

watch(() => ui.theme, () => view?.requestMeasure())
watch(changes, (n) => tabs.update(props.tab.id, { dirty: n > 0 }))

const cur = computed(() => results.value[activeResult.value])
const tabLabel = (r: QueryResult, i: number) => r.kind === 'rows' || r.kind === 'doc' || r.kind === 'text' ? `${t('console.result')} ${i + 1}` : r.kind === 'error' ? t('console.error') : `${t('console.exec')} ${i + 1}`
const tabIcon = (r: QueryResult) => r.kind === 'rows' ? 'table' : r.kind === 'error' ? 'error' : r.kind === 'doc' ? 'code' : r.kind === 'text' ? 'text' : 'check'

// 结果区高度拖动
function startSplit(e: PointerEvent) {
  const host = (e.currentTarget as HTMLElement).parentElement!
  const rect = host.getBoundingClientRect()
  const move = (ev: PointerEvent) => { splitH.value = Math.min(0.85, Math.max(0.15, (ev.clientY - rect.top) / rect.height)) }
  const up = () => { window.removeEventListener('pointermove', move); window.removeEventListener('pointerup', up); tabs.setParams(props.tab.id, { splitH: splitH.value }) }
  window.addEventListener('pointermove', move)
  window.addEventListener('pointerup', up)
}
</script>

<template>
  <div class="console" :class="{ prod: conn?.env === 'prod' }">
    <div class="lm-toolbar bar">
      <Btn size="sm" variant="primary" icon="play" :disabled="running" :title="$t('console.runHint')" @click="run(false)">{{ $t('console.run') }}</Btn>
      <IconBtn icon="play-all" :label="$t('console.runAll')" :size="16" :disabled="running" @click="run(true)" />
      <IconBtn icon="stop" :label="$t('console.cancel')" :size="15" :disabled="!running" @click="cancel" />
      <IconBtn v-if="showExplain" icon="explain" :label="$t('console.explain')" :size="16" @click="doExplain" />
      <IconBtn v-if="lang.format" icon="format" :label="$t('console.format')" :size="16" @click="doFormat" />
      <span class="sep" />
      <select v-if="catList.length > 1" class="dbsel" :value="catalog || conn?.params?.database || ''" :title="$t('console.catalog')"
        @change="switchCatalog(($event.target as HTMLSelectElement).value)">
        <option v-for="d in catList" :key="d" :value="d">{{ d }}</option>
      </select>
      <select v-if="dbList.length > 1" class="dbsel" :value="database" @change="useDB(($event.target as HTMLSelectElement).value)">
        <option value="">{{ $t('console.noDb') }}</option>
        <option v-for="d in dbList" :key="d" :value="d">{{ dbDisplayName(conn?.driver, d) }}</option>
      </select>
      <template v-if="!readOnly && showTx">
        <span class="sep" />
        <Btn v-if="!inTx" size="sm" variant="ghost" icon="commit" @click="tx('BEGIN')">{{ $t('console.begin') }}</Btn>
        <template v-else>
          <span class="lm-badge warning">{{ $t('console.inTx') }}</span>
          <Btn size="sm" variant="ghost" icon="check" @click="tx('COMMIT')">{{ $t('console.commit') }}</Btn>
          <Btn size="sm" variant="ghost" icon="rollback" @click="tx('ROLLBACK')">{{ $t('console.rollback') }}</Btn>
        </template>
      </template>
      <span class="lm-spacer" />
      <span v-if="readOnly" class="lm-badge" :title="$t('console.readOnlyHint')">{{ $t('table.readOnly') }}</span>
      <span v-if="conn?.env === 'prod'" class="lm-badge danger">{{ $t('explorer.env.prod') }}</span>
    </div>
    <div class="split">
      <div ref="editorHost" class="editor" :style="{ height: splitH * 100 + '%' }" />
      <div class="splitter" @pointerdown="startSplit" />
      <div class="results">
        <div v-if="explain" class="rtabs"><button class="rt on">{{ $t('console.explain') }}</button><span class="lm-spacer" /><IconBtn icon="close" :size="14" @click="explain = null" /></div>
        <div v-else-if="results.length" class="rtabs">
          <button v-for="(r, i) in results" :key="i" class="rt" :class="{ on: i === activeResult, err: r.kind === 'error' }" @click="activeResult = i">
            <Icon :name="tabIcon(r)" :size="13" />{{ tabLabel(r, i) }}
          </button>
        </div>
        <div class="rbody">
          <template v-if="explain">
            <JsonView v-if="explainJSON !== undefined" :value="explainJSON" :expand-depth="2" />
            <ExplainTree v-else :format="explain.format" :result="explain.result" />
          </template>
          <template v-else-if="cur">
            <template v-if="cur.kind === 'rows'">
              <div v-if="isDocRows" class="dview">
                <Segmented v-model="docView" :options="[{ value: 'table', label: $t('console.viewTable') }, { value: 'json', label: 'JSON' }, { value: 'tree', label: $t('console.viewTree') }]" />
              </div>
              <DataGrid v-if="!isDocRows || docView === 'table'" ref="gridRef" :key="activeResult + ':' + cur.statement" :columns="cur.columns || []" :rows="cur.rows || []"
                :editable="!!cur.editable?.ok" :dialect="dialect" :table="cur.editable?.table" :key-cols="cur.editable?.key || []" :model="gridModel" :extra-menu="relational ? undefined : docMenu"
                @changed="(n: number) => (changes = n)" @submit="submitResult" />
              <pre v-else-if="docView === 'json'" class="plain">{{ docsText }}</pre>
              <div v-else class="treewrap"><JsonTree :value="docs" :expand-depth="0" /></div>
            </template>
            <JsonView v-else-if="cur.kind === 'doc'" :value="cur.doc" />
            <pre v-else-if="cur.kind === 'text'" class="plain">{{ cur.text }}</pre>
            <div v-else class="msg" :class="{ bad: cur.kind === 'error' }">
              <code class="stmt">{{ cur.statement.length > 400 ? cur.statement.slice(0, 400) + '…' : cur.statement }}</code>
              <p v-if="cur.kind === 'error'">{{ cur.error }}</p>
              <p v-else>{{ $t('console.affected', { n: cur.affected }) }}<span v-if="cur.last_insert_id"> · LAST_INSERT_ID = {{ cur.last_insert_id }}</span></p>
            </div>
          </template>
          <div v-else class="hint">
            <p>{{ $t('console.emptyHint') }}</p>
            <p class="keys"><span class="lm-kbd">⌘/Ctrl + Enter</span> {{ $t('console.run') }} · <span class="lm-kbd">⌘/Ctrl + Shift + Enter</span> {{ $t('console.runAll') }}</p>
          </div>
        </div>
        <div v-if="cur && !explain" class="rstatus">
          <span v-if="cur.kind === 'rows'">{{ cur.rows?.length || 0 }}{{ cur.has_more ? '+' : '' }} {{ $t('table.rows') }}</span>
          <button v-if="cur.kind === 'rows' && cur.has_more" class="link" @click="fetchMore">{{ $t('console.fetchMore') }}</button>
          <span>· {{ cur.duration_ms }} ms</span>
          <span v-if="cur.kind === 'rows' && !cur.editable?.ok && cur.editable?.reason" class="lm-faint lm-ellipsis">· {{ cur.editable.reason }}</span>
          <span class="lm-spacer" />
          <IconBtn v-if="cur.kind === 'rows' && conn" icon="download" :label="$t('table.export')" :size="15" @click="openExport({ conn: conn!, database, sql: cur.statement, catalog })" />
          <Btn v-if="changes" size="sm" variant="primary" icon="check" @click="submitResult">{{ $t('table.submit') }} {{ changes }}</Btn>
        </div>
      </div>
    </div>
    <Modal :open="!!docModal" :title="$t('console.document')" :width="720" :padded="false" @update:open="(v: boolean) => !v && (docModal = null)">
      <div v-if="docModal" class="docbody"><JsonView :value="docModal.value" :expand-depth="2" /></div>
    </Modal>
  </div>
</template>

<style scoped>
.console { flex: 1; display: flex; flex-direction: column; min-height: 0; }
.console.prod { box-shadow: inset 0 2px 0 var(--danger); }
.bar { gap: 4px; }
.dbsel { height: 26px; border: 1px solid var(--border); border-radius: 5px; background: var(--bg); font-size: 12.5px; max-width: 200px; }
.split { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.editor { min-height: 60px; overflow: hidden; }
.editor :deep(.cm-editor) { height: 100%; }
.splitter { height: 5px; flex: none; cursor: row-resize; background: var(--bg-soft); border-top: 1px solid var(--border); border-bottom: 1px solid var(--border); }
.results { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.rtabs { height: 30px; flex: none; display: flex; align-items: stretch; border-bottom: 1px solid var(--border); background: var(--bg-soft); overflow-x: auto; }
.rt { display: flex; align-items: center; gap: 5px; padding: 0 12px; border: 0; border-right: 1px solid var(--border); background: none; color: var(--text-2); font-size: 12px; white-space: nowrap; }
.rt.on { background: var(--bg); color: var(--text); }
.rt.err { color: var(--danger); }
.rbody { flex: 1; min-height: 0; display: flex; flex-direction: column; position: relative; }
.dview { flex: none; display: flex; align-items: center; padding: 6px 8px; border-bottom: 1px solid var(--border); }
.plain { flex: 1; min-height: 0; overflow: auto; margin: 0; padding: 8px 12px 16px; font-family: var(--font-mono); font-size: 12.5px; line-height: 1.55; white-space: pre; color: var(--text); }
.treewrap { flex: 1; min-height: 0; overflow: auto; }
.msg { margin: 12px; padding: 12px 14px; border-radius: var(--radius-m); background: var(--bg-soft); font-size: 13px; overflow: auto; }
.msg.bad { background: var(--danger-bg); color: var(--danger); }
.msg p { margin: 8px 0 0; white-space: pre-wrap; font-family: var(--font-mono); font-size: 12.5px; }
.msg.mono { font-family: var(--font-mono); font-size: 12px; white-space: pre; flex: 1; }
.stmt { display: block; font-family: var(--font-mono); font-size: 12px; color: var(--text-2); white-space: pre-wrap; }
.hint { margin: auto; text-align: center; color: var(--text-3); font-size: 12.5px; }
.keys { margin-top: 6px; }
.rstatus { height: 30px; flex: none; display: flex; align-items: center; gap: 6px; padding: 0 8px 0 12px; border-top: 1px solid var(--border); font-size: 12px; color: var(--text-2); background: var(--bg-soft); }
.link { border: 0; background: none; color: var(--accent); padding: 0; font-size: 12px; }
.docbody { height: calc(60vh / var(--app-zoom)); display: flex; flex-direction: column; min-height: 0; }
</style>
