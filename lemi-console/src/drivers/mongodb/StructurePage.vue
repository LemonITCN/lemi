<script setup lang="ts">
// MongoDB 集合的结构页（替换通用的只读结构标签）：字段（抽样推断的类型分布）、索引、校验规则（级别与动作）、集合选项。
// 改了索引、校验规则或选项后先预览将执行的命令（POST /designer，服务端比对现状只生成需要的 createIndex / dropIndex / collMod），
// 确认后执行。视图、GridFS 桶与只读连接只能查看。
import { computed, onMounted, ref, watch } from 'vue'
import type { Tab } from '@/modules/registry'
import Icon from '@/components/icons/Icon.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Btn from '@/components/ui/Btn.vue'
import Modal from '@/components/ui/Modal.vue'
import Segmented from '@/components/ui/Segmented.vue'
import InfoTip from '@/components/ui/InfoTip.vue'
import JsonView from '@/components/json/JsonView.vue'
import SqlView from '@/components/code/SqlView.vue'
import CodeEditor from './CodeEditor.vue'
import { api } from '@/api/client'
import { fetchCollection, formatBytes, type CollectionInfo } from '@/lib/meta'
import { canWriteConn } from '@/lib/dialect'
import { confirmDialog } from '@/lib/confirm'
import { useConns, openers } from '@/stores/conns'
import { useTabs } from '@/stores/tabs'
import { useToast } from '@/stores/toast'
import { displayText } from '@/modules/grid/model'
import { errorText, i18n, isZh } from '@/i18n'

const props = defineProps<{ tab: Tab; active: boolean }>()
const conns = useConns()
const tabs = useTabs()
const toast = useToast()
const t = i18n.global.t

const conn = computed(() => conns.byId[props.tab.params.connectionId])
const db = computed<string>(() => props.tab.params.database || '')
const name = computed<string>(() => props.tab.params.name || '')
const catalog = computed<string>(() => props.tab.params.catalog || '')
const info = ref<CollectionInfo | null>(null)
const loading = ref(false)
const error = ref('')
const SECTION_OF: Record<string, string> = { settings: 'options', stats: 'fields', mapping: 'fields' }
const section = ref<string>(SECTION_OF[props.tab.params.section] || props.tab.params.section || 'fields')
watch(section, (s) => tabs.setParams(props.tab.id, { section: s }))

/** 能不能改：可写连接上的普通集合与时序集合 */
const canEdit = computed(() => !!conn.value && canWriteConn(conn.value) && (info.value?.kind === 'collection' || info.value?.kind === 'timeseries'))

// ---------- 编辑状态 ----------

interface IndexRow { id: number; name: string; keys: string; unique: boolean; sparse: boolean; hidden: boolean; ttl: string; partial: string; options: string; existing: boolean }
let seq = 0
const rows = ref<IndexRow[]>([])
const validatorText = ref('')
const level = ref('strict')
const action = ref('error')
const optionsText = ref('')
const orig = ref({ indexes: '', validator: '', level: 'strict', action: 'error', options: '' })

const json = (v: unknown, pretty = false) => (v === undefined || v === null ? '' : JSON.stringify(v, null, pretty ? 2 : undefined))
function omit(o: unknown, keys: string[]): Record<string, unknown> | null {
  if (!o || typeof o !== 'object' || Array.isArray(o)) return null
  const out: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(o as Record<string, unknown>)) if (!keys.includes(k)) out[k] = v
  return Object.keys(out).length ? out : null
}
const rowsKey = (list: IndexRow[]) => JSON.stringify(list.map((r) => [r.name, r.keys, r.unique, r.sparse, r.hidden, r.ttl, r.partial, r.options]))

function initEdit(ci: CollectionInfo) {
  rows.value = ci.indexes.map((ix) => {
    const o = (ix.options || {}) as Record<string, unknown>
    return { id: ++seq, name: ix.name, keys: json(ix.keys), unique: !!ix.unique, sparse: !!ix.sparse, hidden: !!o.hidden, ttl: ix.ttl === null || ix.ttl === undefined ? '' : String(ix.ttl),
      partial: json(ix.partial), options: json(omit(ix.options, ['hidden'])), existing: true }
  })
  const st = (ci.settings || {}) as Record<string, unknown>
  validatorText.value = json(ci.validator, true)
  level.value = typeof st.validationLevel === 'string' ? st.validationLevel : 'strict'
  action.value = typeof st.validationAction === 'string' ? st.validationAction : 'error'
  optionsText.value = json(omit(st, ['validationLevel', 'validationAction']), true)
  orig.value = { indexes: rowsKey(rows.value), validator: validatorText.value, level: level.value, action: action.value, options: optionsText.value }
}

const changed = computed(() => ({
  indexes: rowsKey(rows.value) !== orig.value.indexes,
  validator: validatorText.value.trim() !== orig.value.validator.trim(),
  level: level.value !== orig.value.level,
  action: action.value !== orig.value.action,
  options: optionsText.value.trim() !== orig.value.options.trim(),
}))
const dirty = computed(() => Object.values(changed.value).some(Boolean))
watch(dirty, (d) => tabs.update(props.tab.id, { dirty: d }))

async function load(force = false) {
  if (!conn.value) return
  if (dirty.value && !force && !(await confirmDialog({ title: t('table.discardTitle'), message: t('mongodb.st.discardHint'), danger: true, okText: t('table.discard') }))) return
  loading.value = true
  error.value = ''
  try {
    info.value = await fetchCollection(conn.value.id, db.value, name.value, catalog.value)
    initEdit(info.value)
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  if (conn.value) load(true)
  else if (!conns.list.length && !conns.loading) conns.load()
})
watch(conn, (c) => { if (c && !info.value && !loading.value) load(true) })

const sections = computed(() => {
  const i = info.value
  const out = [{ value: 'fields', label: t('structure.fields') }]
  if (i && i.kind !== 'view') out.push({ value: 'indexes', label: t('structure.indexes') })
  if (i && (i.kind === 'collection' || i.validator)) out.push({ value: 'validator', label: t('structure.validator') })
  out.push({ value: 'options', label: t('mongodb.st.options') })
  return out
})
watch(sections, (list) => { if (info.value && !list.some((s) => s.value === section.value)) section.value = 'fields' })

const fmtInt = (n: number) => Math.round(n).toLocaleString(isZh() ? 'zh-CN' : 'en-US')
const pct = (x: number) => (x >= 0.995 || x === 0 ? Math.round(x * 100) : Math.round(x * 1000) / 10) + '%'
const stats = computed(() => {
  const s = info.value?.stats
  if (!s) return [] as [string, string][]
  const out: [string, string][] = [[t('structure.count'), fmtInt(s.count)], [t('structure.size'), formatBytes(s.size)]]
  if (s.storage_size) out.push([t('structure.storage'), formatBytes(s.storage_size)])
  if (s.index_size) out.push([t('structure.indexSize'), formatBytes(s.index_size)])
  return out
})
const types = (m: Record<string, number>) => Object.entries(m || {}).sort((a, b) => b[1] - a[1])

function addIndex() {
  rows.value.push({ id: ++seq, name: '', keys: '', unique: false, sparse: false, hidden: false, ttl: '', partial: '', options: '', existing: false })
}
function removeIndex(id: number) { rows.value = rows.value.filter((r) => r.id !== id) }
function revert() { if (info.value) initEdit(info.value) }

// ---------- 预览与执行 ----------

const plan = ref<{ statements: string[]; warnings: string[] } | null>(null)
const planErr = ref('')
const busy = ref(false)
const formErr = ref('')

/** JSON 对象（空串为 null）；不合法时抛出带名称的错误。 */
function obj(text: string, what: string, required = false): Record<string, unknown> | null {
  const s = text.trim()
  if (!s) {
    if (required) throw new Error(t('mongodb.st.required', { what }))
    return null
  }
  let v: unknown
  try { v = JSON.parse(s) } catch { throw new Error(t('mongodb.st.badJSON', { what })) }
  if (!v || typeof v !== 'object' || Array.isArray(v)) throw new Error(t('mongodb.st.badJSON', { what }))
  return v as Record<string, unknown>
}

function spec(): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  const ch = changed.value
  if (ch.indexes) {
    const names = new Set<string>()
    out.indexes = rows.value.filter((r) => r.name !== '_id_').map((r, i) => {
      const what = r.name || t('mongodb.st.indexN', { n: i + 1 })
      const keys = obj(r.keys, t('mongodb.st.keysOf', { name: what }), true)
      if (!Object.keys(keys!).length) throw new Error(t('mongodb.st.required', { what: t('mongodb.st.keysOf', { name: what }) }))
      if (r.name) {
        if (names.has(r.name)) throw new Error(t('mongodb.st.dupName', { name: r.name }))
        names.add(r.name)
      }
      let ttl: number | null = null
      if (r.ttl.trim()) {
        ttl = Number(r.ttl)
        if (!Number.isInteger(ttl) || ttl < 0) throw new Error(t('mongodb.st.badTTL', { name: what }))
      }
      return { name: r.name.trim(), keys, unique: r.unique, sparse: r.sparse, hidden: r.hidden, ttl, partial: obj(r.partial, t('mongodb.st.partialOf', { name: what })),
        options: obj(r.options, t('mongodb.st.optionsOf', { name: what })) }
    })
  }
  if (ch.validator) out.validator = obj(validatorText.value, t('structure.validator'))
  if (ch.level || ch.validator) out.validation_level = level.value
  if (ch.action || ch.validator) out.validation_action = action.value
  if (ch.options) out.options = obj(optionsText.value, t('mongodb.st.options')) || {}
  return out
}

function body(execute: boolean, s: Record<string, unknown>) {
  const b: Record<string, unknown> = { db: db.value, table: name.value, spec: s, execute }
  if (catalog.value) b.catalog = catalog.value
  return b
}

let lastSpec: Record<string, unknown> = {}

async function preview() {
  formErr.value = ''
  try { lastSpec = spec() } catch (e: any) { formErr.value = e.message; return }
  busy.value = true
  planErr.value = ''
  try {
    const r = await api.post(`/connections/${conn.value!.id}/designer`, body(false, lastSpec))
    plan.value = { statements: r.statements || [], warnings: r.warnings || [] }
  } catch (e) {
    formErr.value = errorText(e)
  } finally {
    busy.value = false
  }
}

async function execute() {
  if (!plan.value?.statements.length) return
  if (conn.value?.env === 'prod' && !(await confirmDialog({ title: t('table.prodTitle'), message: t('mongodb.st.prodHint', { name: conn.value.name }), danger: true, okText: t('designer.execute') }))) return
  busy.value = true
  planErr.value = ''
  try {
    const r = await api.post(`/connections/${conn.value!.id}/designer`, body(true, lastSpec))
    if (r.failed_at >= 0) {
      planErr.value = t('explorer.actFailed', { n: r.failed_at + 1, applied: r.applied, err: r.error || '' })
      return
    }
    toast.success(t('mongodb.st.applied', { n: r.applied }))
    plan.value = null
    await load(true)
  } catch (e) {
    planErr.value = errorText(e)
  } finally {
    busy.value = false
  }
}

const levelOptions = ['strict', 'moderate', 'off']
const actionOptions = ['error', 'warn', 'errorAndLog']
</script>

<template>
  <div class="ms">
    <div class="lm-toolbar">
      <Icon name="columns" :size="16" class="ticon" />
      <span class="title lm-ellipsis">{{ name }}</span>
      <span v-if="info?.kind" class="lm-badge">{{ info.kind }}</span>
      <span class="lm-faint where lm-ellipsis">{{ db }}</span>
      <span class="lm-spacer" />
      <template v-if="canEdit && section !== 'fields'">
        <IconBtn icon="undo" :size="16" :label="$t('designer.resetChanges')" :disabled="!dirty" @click="revert" />
        <Btn size="sm" :variant="dirty ? 'primary' : 'secondary'" icon="code" :disabled="!dirty" :loading="busy && !plan" @click="preview">{{ $t('table.previewCmd') }}</Btn>
        <span class="sep" />
      </template>
      <IconBtn icon="table" :size="16" :label="$t('explorer.openData')" @click="conn && openers.table(tabs, conn, db, name, catalog ? { catalog } : {})" />
      <IconBtn icon="terminal" :size="16" :label="$t('explorer.newConsole')" @click="conn && openers.console(tabs, conn, db, { catalog, sql: `db.getCollection(${JSON.stringify(name)}).getIndexes()` })" />
      <IconBtn icon="refresh" :size="16" :label="$t('common.refresh')" :disabled="loading" @click="load()" />
    </div>
    <div v-if="info" class="subbar">
      <div class="seg-wrap"><Segmented v-model="section" :options="sections" /></div>
      <span class="lm-spacer" />
      <span v-for="[k, v] in stats" :key="k" class="stat"><span class="lm-faint">{{ k }}</span> {{ v }}</span>
    </div>
    <div class="body">
      <div v-if="error" class="err"><Icon name="error" :size="16" /><span>{{ error }}</span></div>
      <div v-else-if="!info" class="lm-empty">{{ $t('common.loading') }}</div>
      <template v-else>
        <p v-if="formErr" class="err inline" role="alert"><Icon name="error" :size="14" /><span>{{ formErr }}</span></p>

        <!-- 字段 -->
        <div v-if="section === 'fields'" class="pane">
          <div class="cap">
            <span>{{ $t('structure.fieldCount', { n: info.fields.length }) }}</span>
            <InfoTip v-if="info.sampled" :text="$t('structure.sampled', { n: info.sampled })" />
          </div>
          <div v-if="!info.fields.length" class="lm-empty">{{ $t('structure.noFields') }}</div>
          <div v-else class="scroll-x">
            <table class="lm-table">
              <thead><tr><th>{{ $t('structure.field') }}</th><th>{{ $t('structure.types') }}</th><th class="r">{{ $t('structure.present') }}</th><th>{{ $t('structure.sample') }}</th></tr></thead>
              <tbody>
                <tr v-for="f in info.fields" :key="f.name">
                  <td class="lm-mono fname" :class="{ key: info.key?.includes(f.name), nested: f.name.includes('.') }"><Icon v-if="info.key?.includes(f.name)" name="key" :size="11" class="pk" />{{ f.name }}</td>
                  <td><span v-for="[ty, share] in types(f.types)" :key="ty" class="ty">{{ ty }}<span v-if="Object.keys(f.types).length > 1" class="lm-faint"> {{ pct(share) }}</span></span></td>
                  <td class="r num">{{ info.sampled ? pct(f.count / info.sampled) : fmtInt(f.count) }}</td>
                  <td class="lm-mono sample lm-ellipsis" :title="f.sample !== undefined ? displayText(f.sample) : ''">{{ f.sample !== undefined ? displayText(f.sample) : '' }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- 索引 -->
        <div v-else-if="section === 'indexes'" class="pane">
          <div class="scroll-x">
            <table class="lm-table ix">
              <thead>
                <tr>
                  <th>{{ $t('structure.indexName') }}</th><th class="keys">{{ $t('structure.keys') }}</th>
                  <th class="c">{{ $t('mongodb.st.unique') }}</th><th class="c">{{ $t('mongodb.st.sparse') }}</th><th class="c">{{ $t('mongodb.st.hidden') }}</th>
                  <th class="ttl">{{ $t('mongodb.st.ttl') }}</th><th>{{ $t('mongodb.st.partial') }}</th><th>{{ $t('mongodb.st.more') }}</th><th v-if="canEdit" class="act" />
                </tr>
              </thead>
              <tbody>
                <tr v-for="r in rows" :key="r.id" :class="{ fresh: !r.existing }">
                  <td><input v-model="r.name" class="cell lm-mono" spellcheck="false" :placeholder="$t('mongodb.st.autoName')" :readonly="!canEdit || r.existing" /></td>
                  <td class="keys"><input v-model="r.keys" class="cell lm-mono" spellcheck="false" placeholder='{"age": 1}' :readonly="!canEdit || r.name === '_id_'" /></td>
                  <td class="c"><input v-model="r.unique" type="checkbox" :disabled="!canEdit || r.name === '_id_'" /></td>
                  <td class="c"><input v-model="r.sparse" type="checkbox" :disabled="!canEdit || r.name === '_id_'" /></td>
                  <td class="c"><input v-model="r.hidden" type="checkbox" :disabled="!canEdit || r.name === '_id_'" /></td>
                  <td class="ttl"><input v-model="r.ttl" class="cell lm-mono" inputmode="numeric" spellcheck="false" :readonly="!canEdit || r.name === '_id_'" /></td>
                  <td><input v-model="r.partial" class="cell lm-mono" spellcheck="false" placeholder='{"status": "active"}' :readonly="!canEdit || r.name === '_id_'" /></td>
                  <td><input v-model="r.options" class="cell lm-mono" spellcheck="false" placeholder='{"collation": {"locale": "zh"}}' :readonly="!canEdit || r.name === '_id_'" /></td>
                  <td v-if="canEdit" class="act"><IconBtn v-if="r.name !== '_id_'" icon="trash" :size="14" :label="$t('common.delete')" @click="removeIndex(r.id)" /></td>
                </tr>
              </tbody>
            </table>
          </div>
          <Btn v-if="canEdit" class="add" size="sm" variant="ghost" icon="plus" @click="addIndex">{{ $t('mongodb.st.addIndex') }}</Btn>
        </div>

        <!-- 校验规则 -->
        <div v-else-if="section === 'validator'" class="pane">
          <div class="vrow">
            <label class="lm-field sm">
              <span class="lm-label">{{ $t('mongodb.st.level') }}</span>
              <select v-model="level" class="lm-select" :disabled="!canEdit">
                <option v-for="l in levelOptions" :key="l" :value="l">{{ l }} · {{ $t('mongodb.st.levelOf.' + l) }}</option>
              </select>
            </label>
            <label class="lm-field sm">
              <span class="lm-label">{{ $t('mongodb.st.action') }}</span>
              <select v-model="action" class="lm-select" :disabled="!canEdit">
                <option v-for="a in actionOptions" :key="a" :value="a">{{ a }} · {{ $t('mongodb.st.actionOf.' + a) }}</option>
              </select>
            </label>
          </div>
          <CodeEditor v-model="validatorText" :readonly="!canEdit" height="calc(100vh / var(--app-zoom) - 300px)" placeholder='{"$jsonSchema": {"bsonType": "object", "required": ["name"]}}' />
        </div>

        <!-- 集合选项 -->
        <div v-else class="pane">
          <div v-if="canEdit" class="cap"><span>{{ $t('mongodb.st.options') }}</span><InfoTip :width="320" :text="$t('mongodb.st.optionsHint')" /></div>
          <CodeEditor v-if="canEdit" v-model="optionsText" height="calc(100vh / var(--app-zoom) - 300px)" placeholder="{}" />
          <div v-else-if="info.settings" class="json"><JsonView :value="info.settings" :expand-depth="3" /></div>
          <div v-else class="lm-empty">{{ $t('mongodb.st.noOptions') }}</div>
        </div>
      </template>
    </div>

    <Modal :open="!!plan" :title="$t('table.previewCmd')" :width="720" @update:open="(v: boolean) => !v && (plan = null)">
      <div class="plan">
        <p v-for="(w, i) in plan?.warnings || []" :key="i" class="warn-line"><Icon name="warning" :size="14" />{{ w }}</p>
        <SqlView v-if="plan?.statements.length" :code="plan.statements.join('\n')" lang="mongo" :line-numbers="false" wrap max-height="calc(50vh / var(--app-zoom))" />
        <p v-else class="lm-empty">{{ $t('mongodb.st.noChanges') }}</p>
        <p v-if="planErr" class="err inline" role="alert"><Icon name="error" :size="14" /><span>{{ planErr }}</span></p>
      </div>
      <template #footer>
        <Btn @click="plan = null">{{ $t('common.cancel') }}</Btn>
        <Btn :variant="conn?.env === 'prod' ? 'danger' : 'primary'" icon="play" :loading="busy" :disabled="!plan?.statements.length" @click="execute">{{ $t('designer.execute') }}</Btn>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.ms { display: flex; flex-direction: column; flex: 1; min-height: 0; height: 100%; min-width: 0; }
.ticon { color: var(--text-2); margin: 0 2px 0 4px; }
.title { font-weight: 500; font-size: 13px; min-width: 0; }
.where { font-size: 12px; min-width: 0; }
.subbar { flex: none; display: flex; align-items: center; gap: 12px; padding: 6px 12px; border-bottom: 1px solid var(--border); min-width: 0; flex-wrap: wrap; }
.seg-wrap { min-width: 0; overflow-x: auto; scrollbar-width: none; }
.seg-wrap::-webkit-scrollbar { display: none; }
.stat { font-size: 12px; white-space: nowrap; font-variant-numeric: tabular-nums; }
.body { flex: 1; min-height: 0; overflow: auto; position: relative; }
.pane { padding: 12px 16px 40px; min-width: 0; display: flex; flex-direction: column; gap: 10px; }
.cap { display: flex; align-items: center; gap: 4px; font-size: 12.5px; color: var(--text-2); }
.scroll-x { overflow-x: auto; border: 1px solid var(--border); border-radius: var(--radius-l); }
.fname { white-space: nowrap; }
.fname.key { font-weight: 600; }
.fname.nested { color: var(--text-2); }
.pk { color: var(--c-yellow); display: inline-block; margin-right: 4px; vertical-align: -1px; }
.ty { display: inline-flex; align-items: center; margin-right: 10px; font-size: 12.5px; white-space: nowrap; font-family: var(--font-mono); }
.r { text-align: right !important; }
.c { text-align: center !important; width: 52px; }
.num { font-variant-numeric: tabular-nums; white-space: nowrap; }
.sample { max-width: 320px; color: var(--text-2); }
.ix td { padding: 3px 6px; vertical-align: middle; }
.ix .keys { min-width: 200px; }
.ix .ttl { width: 90px; }
.ix .act { width: 36px; }
.ix tr.fresh td { background: var(--accent-soft); }
.cell { width: 100%; min-width: 110px; height: 26px; border: 1px solid transparent; border-radius: 4px; background: transparent; padding: 0 6px; font-size: 12.5px; color: var(--text); }
.cell:hover:not([readonly]) { border-color: var(--border); }
.cell:focus { outline: none; border-color: var(--accent); background: var(--bg); }
.cell[readonly] { color: var(--text-2); }
.add { align-self: flex-start; }
.vrow { display: flex; gap: 12px; flex-wrap: wrap; }
.vrow .lm-field { min-width: 220px; }
.json { border: 1px solid var(--border); border-radius: var(--radius-l); overflow: hidden; }
.err { margin: 16px; padding: 12px 14px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); display: flex; gap: 8px; align-items: flex-start; font-size: 13px; white-space: pre-wrap; word-break: break-word; }
.err.inline { margin: 12px 16px 0; padding: 8px 10px; }
.plan { display: flex; flex-direction: column; gap: 10px; }
.plan .err.inline { margin: 0; }
.warn-line { display: flex; align-items: flex-start; gap: 6px; margin: 0; font-size: 13px; color: var(--warning); line-height: 1.5; }
.warn-line .lm-icon { margin-top: 2px; flex: none; }
@media (max-width: 760px) { .pane { padding: 10px 10px 40px; } .subbar { padding: 6px 10px; } }
</style>
