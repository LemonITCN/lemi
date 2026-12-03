<script setup lang="ts">
// Elasticsearch 连接的结构标签（替换通用结构页，docs/drivers/elasticsearch.md §7、§8、§12）：
//   索引：概览、映射（字段树，追加字段）、设置（动态设置可以直接改）、别名（添加、去掉）；
//   别名：指向的索引与合并的映射；数据流：后备索引、模板、时间字段与映射；模板：定义（可编辑）。
// 修改一律走 POST /designer 或 /actions 先预览再执行（PlanDialog）。
import { computed, onMounted, reactive, ref, watch } from 'vue'
import type { Tab } from '@/modules/registry'
import Icon from '@/components/icons/Icon.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Btn from '@/components/ui/Btn.vue'
import Menu, { type MenuItem } from '@/components/ui/Menu.vue'
import Segmented from '@/components/ui/Segmented.vue'
import InfoTip from '@/components/ui/InfoTip.vue'
import JsonView from '@/components/json/JsonView.vue'
import CodeEditor from './CodeEditor.vue'
import { fetchCollection, formatBytes, type CollectionInfo } from '@/lib/meta'
import { compactJSON } from '@/lib/cells'
import { canWriteConn, hasCap } from '@/lib/dialect'
import { useConns, openers } from '@/stores/conns'
import { useTabs } from '@/stores/tabs'
import { openStructure } from '@/modules/structure'
import { errorText, i18n, isZh } from '@/i18n'
import { nodeMenu, openPlan, aliasFields, runEsAction } from './ui'
import { buildProperties, countFields, flattenSettings, isDynamic, mappingMeta, mappingTree, parseObject, settingValue, templateRef, type FieldRow, type MappingNode } from './forms'

const props = defineProps<{ tab: Tab; active: boolean }>()
const conns = useConns()
const tabs = useTabs()
const t = i18n.global.t

const conn = computed(() => conns.byId[props.tab.params.connectionId])
const db = computed<string>(() => props.tab.params.database || '_')
const name = computed<string>(() => props.tab.params.name || '')
const catalog = computed<string>(() => props.tab.params.catalog || '')
const tpl = computed(() => templateRef(name.value))
const info = ref<CollectionInfo | null>(null)
const loading = ref(false)
const error = ref('')
const canWrite = computed(() => !!conn.value && canWriteConn(conn.value) && hasCap(conn.value, 'ddl'))
const extra = computed<Record<string, any>>(() => (info.value?.extra || {}) as Record<string, any>)
const kind = computed(() => info.value?.kind || (tpl.value ? 'template' : 'index'))

async function load() {
  if (!conn.value) return
  loading.value = true
  error.value = ''
  try {
    info.value = await fetchCollection(conn.value.id, db.value, name.value, catalog.value)
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  if (conn.value) load()
  else if (!conns.list.length && !conns.loading) conns.load()
})
watch(conn, (c) => { if (c && !info.value && !loading.value) load() })

// ---------- 分区 ----------
const SECTION_OF: Record<string, string> = { fields: 'overview', stats: 'overview', indexes: 'overview', mapping: 'mapping', settings: 'settings' }
const section = ref<string>(tpl.value ? 'definition' : SECTION_OF[props.tab.params.section] || props.tab.params.section || 'overview')
const sections = computed(() => {
  const k = kind.value
  const o = (v: string) => ({ value: v, label: t('es.st.' + v) })
  if (k === 'template') return [o('definition')]
  if (k === 'alias') return [o('overview'), o('mapping')]
  if (k === 'datastream') return [o('overview'), o('mapping'), o('settings')]
  if (k === 'index') return [o('overview'), o('mapping'), o('settings'), o('aliases')]
  return [o('mapping'), o('settings')]
})
watch(sections, (list) => { if (info.value && !list.some((s) => s.value === section.value)) section.value = list[0].value })
watch(section, (s) => tabs.setParams(props.tab.id, { section: s }))

const title = computed(() => tpl.value?.name || name.value)
const kindLabel = computed(() => (i18n.global.te('es.st.kind.' + kind.value) ? t('es.st.kind.' + kind.value) : kind.value))

// ---------- 概览 ----------
const fmtInt = (n: unknown) => (typeof n === 'number' ? Math.round(n).toLocaleString(isZh() ? 'zh-CN' : 'en-US') : String(n ?? ''))
function fmtDate(v: unknown): string {
  const n = typeof v === 'string' && /^\d+$/.test(v) ? Number(v) : typeof v === 'number' ? v : NaN
  if (!Number.isFinite(n)) return v === undefined || v === null ? '' : String(v)
  return new Date(n).toLocaleString(isZh() ? 'zh-CN' : 'en-US')
}
const facts = computed(() => {
  const i = info.value
  if (!i) return [] as [string, string][]
  const x = extra.value
  const out: [string, string][] = []
  const add = (k: string, v: unknown) => { if (v !== undefined && v !== null && v !== '') out.push([t('es.st.' + k), typeof v === 'string' ? v : typeof v === 'number' ? fmtInt(v) : compactJSON(v, 200)]) }
  add('status', x.status)
  if (i.stats) {
    add('docs', fmtInt(i.stats.count))
    add('size', formatBytes(i.stats.size))
    if (i.stats.storage_size) add('storage', formatBytes(i.stats.storage_size))
  }
  add('shards', x.primaries)
  add('replicas', x.replicas)
  add('template', x.template)
  add('timestampField', x.timestamp_field)
  add('generation', x.generation)
  add('uuid', x.uuid)
  if (x.creation_date !== undefined) add('created', fmtDate(x.creation_date))
  return out
})
const health = computed(() => String(extra.value.health || ''))
/** 别名指向的索引：[{index, is_write_index, filter, routing}] */
const aliasIndices = computed<Record<string, any>[]>(() => (Array.isArray(extra.value.indices) ? extra.value.indices : []).map((x: any) => (typeof x === 'string' ? { index: x } : x)))
/** 数据流的后备索引（字符串或 {index_name}） */
const backing = computed<string[]>(() => (Array.isArray(extra.value.backing_indices) ? extra.value.backing_indices : []).map((x: any) => (typeof x === 'string' ? x : x?.index_name || x?.index || '')).filter(Boolean))

function openObject(n: string) {
  if (conn.value) openStructure(conn.value, { database: db.value, name: n, catalog: catalog.value })
}

// ---------- 映射 ----------
const mapView = ref('tree')
const tree = computed<MappingNode[]>(() => mappingTree(info.value?.mapping))
const fieldCount = computed(() => countFields(tree.value))
const meta = computed(() => mappingMeta(info.value?.mapping))
const collapsed = reactive<Record<string, boolean>>({})
const treeRows = computed(() => {
  const out: { n: MappingNode; depth: number }[] = []
  const walk = (list: MappingNode[], depth: number) => {
    for (const n of list) {
      out.push({ n, depth })
      if (n.children.length && !collapsed[n.path + (n.multi ? '#m' : '')]) walk(n.children, depth + 1)
    }
  }
  walk(tree.value, 0)
  return out.slice(0, 5000)
})
const canAddFields = computed(() => canWrite.value && ['index', 'alias', 'datastream'].includes(kind.value))

const FIELD_TYPES = ['keyword', 'text', 'match_only_text', 'long', 'integer', 'short', 'byte', 'double', 'float', 'half_float', 'scaled_float', 'unsigned_long',
  'boolean', 'date', 'date_nanos', 'ip', 'geo_point', 'geo_shape', 'object', 'nested', 'flattened', 'binary', 'wildcard', 'version', 'constant_keyword',
  'search_as_you_type', 'dense_vector', 'alias']
const adding = ref(false)
const addRaw = ref(false)
const rows = ref<FieldRow[]>([{ path: '', type: 'keyword', params: '' }])
const rawFields = ref('{\n  "properties": {\n  }\n}')
const addErr = ref('')

function startAdd() {
  adding.value = true
  addErr.value = ''
  rows.value = [{ path: '', type: 'keyword', params: '' }]
}

async function previewFields() {
  addErr.value = ''
  let addFields: Record<string, unknown>
  if (addRaw.value) {
    const o = parseObject(rawFields.value)
    if (!o) { addErr.value = t('es.create.jsonBad', { field: t('es.st.addFields') }); return }
    addFields = o.properties ? o : { properties: o }
  } else {
    const r = buildProperties(rows.value)
    if ('row' in r) { addErr.value = t(r.reason === 'field' ? 'es.st.fieldBad' : 'es.st.paramsBad', { n: r.row }); return }
    if (!Object.keys(r.properties).length) { addErr.value = t('es.st.fieldBad', { n: 1 }); return }
    addFields = r
  }
  const res = await plan(t('es.st.addFields') + ' · ' + title.value, { add_fields: addFields })
  if (res) { adding.value = false; load() }
}

// ---------- 设置 ----------
const settingsFlat = computed(() => flattenSettings(info.value?.settings || {}))
const dynamicList = computed<string[]>(() => (Array.isArray(extra.value.dynamic_settings) ? extra.value.dynamic_settings : []))
const setFilter = ref('')
const edits = reactive<Record<string, string>>({})
const newKey = ref('')
const newVal = ref('')
const editCount = computed(() => Object.keys(edits).length)
const canEditSettings = computed(() => canWrite.value && kind.value === 'index')
const settingRows = computed(() => {
  const q = setFilter.value.trim().toLowerCase()
  return Object.keys(settingsFlat.value).sort()
    .filter((k) => !q || k.toLowerCase().includes(q) || settingsFlat.value[k].toLowerCase().includes(q))
    .map((k) => ({ k, v: settingsFlat.value[k], dyn: isDynamic(k, dynamicList.value) }))
})
const addable = computed(() => dynamicList.value.filter((d) => !d.endsWith('*') && !(d in settingsFlat.value)))

function editSetting(k: string, v: string) {
  if (v === settingsFlat.value[k]) delete edits[k]
  else edits[k] = v
}
function addSetting() {
  const k = newKey.value.trim()
  if (!k) return
  edits[k] = newVal.value
  newKey.value = ''
  newVal.value = ''
}
function revertSettings() { for (const k of Object.keys(edits)) delete edits[k] }
function removeEdit(k: string) { delete edits[k] }

async function previewSettings() {
  const s: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(edits)) s[k] = settingValue(v, settingsFlat.value[k])
  const res = await plan(t('es.st.settings') + ' · ' + title.value, { settings: s })
  if (res) { revertSettings(); load() }
}

// ---------- 别名 ----------
const aliasDefs = computed<Record<string, any>>(() => (extra.value.alias_defs && typeof extra.value.alias_defs === 'object' ? extra.value.alias_defs : {}))
const aliasList = computed(() => (info.value?.aliases || []).map((a) => ({ name: a, def: aliasDefs.value[a] as Record<string, any> | undefined })))

async function addAlias() {
  if (!conn.value) return
  const r = await runEsAction(conn.value, { db: db.value, table: name.value, name: title.value }, 'es_add_alias', aliasFields())
  if (r) { load(); refreshTree() }
}
async function removeAlias(a: string) {
  if (!conn.value) return
  const r = await openPlan({ conn: conn.value, title: t('es.act.es_remove_alias', { name: title.value }) + ' · ' + a, path: '/actions',
    body: { action: 'es_remove_alias', db: db.value, table: name.value, params: { name: a } } })
  if (r) { load(); refreshTree() }
}

// ---------- 模板 ----------
const tplText = ref('')
watch(() => extra.value.template, (v) => { tplText.value = v === undefined ? '' : JSON.stringify(v, null, 2) }, { immediate: true })
const tplKind = computed(() => String(extra.value.template_kind || tpl.value?.kind || 'index_template'))
const tplErr = ref('')
async function saveTemplate() {
  tplErr.value = ''
  const o = parseObject(tplText.value)
  if (!o) { tplErr.value = t('es.template.bodyBad'); return }
  const res = await plan(t('es.template.editTitle') + ' · ' + title.value, { kind: tplKind.value, name: tpl.value?.name || title.value, template: o })
  if (res) load()
}

// ---------- 共用 ----------
async function plan(label: string, spec: Record<string, unknown>) {
  if (!conn.value) return undefined
  const body: Record<string, unknown> = { db: db.value, table: name.value, spec }
  if (catalog.value) body.catalog = catalog.value
  return openPlan({ conn: conn.value, title: label, path: '/designer', body })
}

/** 改了别名等之后刷新对象树里已经展开的 ES 分组 */
function refreshTree() {
  const c = conn.value
  if (!c) return
  for (const g of ['indexes', 'aliases', 'datastreams', 'templates']) {
    const l = { path: ['_', g], catalog: '' }
    if (conns.navLevel(c.id, l)) conns.refreshNav(c.id, l).catch(() => {})
  }
}

const actionMenu = computed<MenuItem[]>(() => {
  const c = conn.value
  const i = info.value
  if (!c || !i || kind.value === 'template') return []
  const node = { key: name.value, path: ['_', name.value], kind: kind.value, name: name.value, icon: '', expandable: false, actions: [], ref: { db: db.value, table: name.value },
    badge: extra.value.status === 'close' || extra.value.status === 'closed' ? 'closed' : kind.value === 'alias' && aliasIndices.value.some((x) => x.is_write_index) ? 'w' : '' }
  return nodeMenu({ conn: c, node, canWrite: canWrite.value, canManage: c.access === 'manage', refresh: () => { load(); refreshTree() } })
})
</script>

<template>
  <div class="es">
    <div class="lm-toolbar">
      <Icon :name="kind === 'template' ? 'template' : kind === 'alias' ? 'link' : kind === 'datastream' ? 'datastream' : 'index'" :size="16" class="ticon" />
      <span class="title lm-ellipsis">{{ title }}</span>
      <span class="lm-badge">{{ kindLabel }}</span>
      <span v-if="health" class="lm-badge" :class="{ success: health === 'green', warning: health === 'yellow', danger: health === 'red' }">{{ health }}</span>
      <span class="lm-spacer" />
      <Menu v-if="actionMenu.length" :items="actionMenu" align="end"><IconBtn icon="more" :size="16" :label="$t('es.menu.more')" /></Menu>
      <template v-if="kind !== 'template'">
        <IconBtn icon="table" :size="16" :label="$t('explorer.openData')" @click="conn && openers.table(tabs, conn, db, name, catalog ? { catalog } : {})" />
        <IconBtn icon="terminal" :size="16" :label="$t('explorer.newConsole')" @click="conn && openers.console(tabs, conn, db, { catalog })" />
      </template>
      <IconBtn icon="refresh" :size="16" :label="$t('common.refresh')" :disabled="loading" @click="load" />
    </div>
    <div v-if="info" class="subbar">
      <div class="seg-wrap"><Segmented v-model="section" :options="sections" /></div>
      <span class="lm-spacer" />
      <span v-for="a in info.aliases || []" :key="a" class="lm-badge accent">{{ a }}</span>
    </div>
    <div class="body">
      <div v-if="error" class="err"><Icon name="error" :size="16" /><span>{{ error }}</span></div>
      <div v-else-if="!info" class="lm-empty">{{ $t('common.loading') }}</div>
      <template v-else>
        <!-- 概览 -->
        <div v-if="section === 'overview'" class="pane">
          <div class="facts">
            <div v-for="[k, v] in facts" :key="k" class="fact"><span class="lm-faint">{{ k }}</span><span class="v lm-mono">{{ v }}</span></div>
          </div>
          <template v-if="kind === 'alias'">
            <div class="cap">{{ $t('es.st.indices') }}</div>
            <div class="scroll-x">
              <table class="lm-table">
                <thead><tr><th>{{ $t('es.st.kind.index') }}</th><th>{{ $t('es.st.writeIndex') }}</th><th>{{ $t('es.st.routing') }}</th><th>{{ $t('es.st.filter') }}</th></tr></thead>
                <tbody>
                  <tr v-for="x in aliasIndices" :key="x.index">
                    <td><button class="link lm-mono" @click="openObject(x.index)">{{ x.index }}</button></td>
                    <td>{{ x.is_write_index ? $t('common.yes') : '' }}</td>
                    <td class="lm-mono">{{ x.routing || x.index_routing || '' }}</td>
                    <td class="lm-mono lm-ellipsis flt" :title="x.filter ? JSON.stringify(x.filter) : ''">{{ x.filter ? compactJSON(x.filter, 200) : '' }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>
          <template v-if="kind === 'datastream' && backing.length">
            <div class="cap">{{ $t('es.st.backing') }}</div>
            <div class="chips"><button v-for="b in backing" :key="b" class="chip lm-mono" @click="openObject(b)">{{ b }}</button></div>
          </template>
        </div>

        <!-- 映射 -->
        <div v-else-if="section === 'mapping'" class="pane">
          <div class="cap">
            <span>{{ $t('es.st.fieldCount', { n: fieldCount }) }}</span>
            <span class="lm-spacer" />
            <Segmented v-model="mapView" :options="[{ value: 'tree', label: $t('es.st.tree') }, { value: 'json', label: $t('es.st.raw') }]" />
            <Btn v-if="canAddFields && !adding" size="sm" icon="plus" @click="startAdd">{{ $t('es.st.addFields') }}</Btn>
          </div>
          <div v-if="adding" class="box">
            <div class="box-head">
              <span>{{ $t('es.st.addFields') }}</span><InfoTip :text="$t('es.st.addFieldsHint')" />
              <span class="lm-spacer" />
              <button class="link" @click="addRaw = !addRaw">{{ addRaw ? $t('es.st.formMode') : $t('es.st.rawMode') }}</button>
            </div>
            <CodeEditor v-if="addRaw" v-model="rawFields" height="180px" />
            <template v-else>
              <div v-for="(r, i) in rows" :key="i" class="frow">
                <input v-model="r.path" class="inp lm-mono fpath" :placeholder="$t('es.st.fieldPath')" spellcheck="false" />
                <input v-model="r.type" class="inp lm-mono ftype" list="es-field-types" :placeholder="$t('es.st.fieldType')" spellcheck="false" />
                <input v-model="r.params" class="inp lm-mono fparams" :placeholder="$t('es.st.fieldParams')" spellcheck="false" />
                <IconBtn icon="minus" :size="14" :label="$t('common.remove')" :disabled="rows.length === 1" @click="rows.splice(i, 1)" />
              </div>
              <datalist id="es-field-types"><option v-for="ft in FIELD_TYPES" :key="ft" :value="ft" /></datalist>
              <button class="link add-row" @click="rows.push({ path: '', type: 'keyword', params: '' })"><Icon name="plus" :size="13" />{{ $t('es.st.addRow') }}</button>
            </template>
            <p v-if="addErr" class="ferr">{{ addErr }}</p>
            <div class="box-foot">
              <Btn size="sm" @click="adding = false">{{ $t('common.cancel') }}</Btn>
              <Btn size="sm" variant="primary" @click="previewFields">{{ $t('es.st.previewChange') }}</Btn>
            </div>
          </div>
          <div v-if="Object.keys(meta).length && mapView === 'tree'" class="meta lm-mono">
            <span v-for="(v, k) in meta" :key="k"><span class="lm-faint">{{ k }}</span> {{ typeof v === 'string' ? v : compactJSON(v, 120) }}</span>
          </div>
          <template v-if="mapView === 'tree'">
            <div v-if="!treeRows.length" class="lm-empty">{{ $t('es.st.noMapping') }}</div>
            <div v-else class="scroll-x">
              <table class="lm-table">
                <thead><tr><th>{{ $t('structure.field') }}</th><th>{{ $t('es.st.type') }}</th><th>{{ $t('es.st.params') }}</th></tr></thead>
                <tbody>
                  <tr v-for="r in treeRows" :key="r.n.path + (r.n.multi ? '#m' : '')">
                    <td class="lm-mono fname" :style="{ paddingLeft: 10 + r.depth * 16 + 'px' }">
                      <button v-if="r.n.children.length" class="tw" @click="collapsed[r.n.path] = !collapsed[r.n.path]"><Icon :name="collapsed[r.n.path] ? 'chevron-right' : 'chevron-down'" :size="12" /></button>
                      <span v-else class="tw-pad" />
                      <span :class="{ multi: r.n.multi }">{{ r.n.name }}</span>
                    </td>
                    <td><span v-if="r.n.type" class="ty">{{ r.n.type }}</span></td>
                    <td class="lm-mono params lm-ellipsis" :title="Object.keys(r.n.params).length ? JSON.stringify(r.n.params) : ''">{{ Object.keys(r.n.params).length ? compactJSON(r.n.params, 300) : '' }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
          </template>
          <div v-else class="json"><JsonView :value="info.mapping || {}" :expand-depth="3" /></div>
        </div>

        <!-- 设置 -->
        <div v-else-if="section === 'settings'" class="pane">
          <div class="cap">
            <input v-model="setFilter" class="inp sfilter" :placeholder="$t('es.st.filterSettings')" spellcheck="false" />
            <InfoTip v-if="canEditSettings" :text="$t('es.st.settingsHint')" />
            <span class="lm-spacer" />
            <template v-if="editCount">
              <span class="lm-faint">{{ $t('es.st.edited', { n: editCount }) }}</span>
              <Btn size="sm" variant="ghost" @click="revertSettings">{{ $t('es.st.revert') }}</Btn>
              <Btn size="sm" variant="primary" @click="previewSettings">{{ $t('es.st.previewChange') }}</Btn>
            </template>
          </div>
          <div v-if="!settingRows.length" class="lm-empty">{{ $t('es.st.noSettings') }}</div>
          <div v-else class="scroll-x">
            <table class="lm-table">
              <thead><tr><th>{{ $t('es.st.settingKey') }}</th><th>{{ $t('es.st.settingValue') }}</th><th /></tr></thead>
              <tbody>
                <tr v-for="r in settingRows" :key="r.k" :class="{ edited: r.k in edits }">
                  <td class="lm-mono skey">{{ r.k }}</td>
                  <td class="sval">
                    <input v-if="canEditSettings && r.dyn" class="inp lm-mono sin" :value="r.k in edits ? edits[r.k] : r.v" spellcheck="false"
                      @change="editSetting(r.k, ($event.target as HTMLInputElement).value)" />
                    <span v-else class="lm-mono">{{ r.v }}</span>
                  </td>
                  <td class="sbadge"><span v-if="r.dyn" class="lm-badge">{{ $t('es.st.dynamic') }}</span></td>
                </tr>
                <tr v-for="(v, k) in edits" v-show="!(k in settingsFlat)" :key="'new:' + k" class="edited">
                  <td class="lm-mono skey">{{ k }}</td><td class="lm-mono sval">{{ v }}</td><td><IconBtn icon="minus" :size="14" :label="$t('common.remove')" @click="removeEdit(k)" /></td>
                </tr>
              </tbody>
            </table>
          </div>
          <div v-if="canEditSettings" class="addset">
            <input v-model="newKey" class="inp lm-mono" list="es-dyn-settings" :placeholder="$t('es.st.settingKey')" spellcheck="false" />
            <datalist id="es-dyn-settings"><option v-for="d in addable" :key="d" :value="d" /></datalist>
            <input v-model="newVal" class="inp lm-mono" :placeholder="$t('es.st.settingValue')" spellcheck="false" @keydown.enter.prevent="addSetting" />
            <Btn size="sm" icon="plus" :disabled="!newKey.trim()" @click="addSetting">{{ $t('es.st.addSetting') }}</Btn>
          </div>
        </div>

        <!-- 别名 -->
        <div v-else-if="section === 'aliases'" class="pane">
          <div class="cap">
            <span>{{ $t('es.st.aliases') }}</span>
            <span class="lm-spacer" />
            <Btn v-if="canWrite" size="sm" icon="plus" @click="addAlias">{{ $t('es.st.addAlias') }}</Btn>
          </div>
          <div v-if="!aliasList.length" class="lm-empty">{{ $t('es.st.noAliases') }}</div>
          <div v-else class="scroll-x">
            <table class="lm-table">
              <thead><tr><th>{{ $t('es.st.aliasName') }}</th><th>{{ $t('es.st.writeIndex') }}</th><th>{{ $t('es.st.filter') }}</th><th /></tr></thead>
              <tbody>
                <tr v-for="a in aliasList" :key="a.name">
                  <td><button class="link lm-mono" @click="openObject(a.name)">{{ a.name }}</button></td>
                  <td>{{ a.def?.is_write_index ? $t('common.yes') : '' }}</td>
                  <td class="lm-mono lm-ellipsis flt">{{ a.def?.filter ? compactJSON(a.def.filter, 200) : '' }}</td>
                  <td class="r"><IconBtn v-if="canWrite" icon="trash" :size="14" :label="$t('es.st.removeAlias')" @click="removeAlias(a.name)" /></td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <!-- 模板定义 -->
        <div v-else-if="section === 'definition'" class="pane def">
          <div class="cap">
            <span class="lm-badge">{{ $t('es.template.' + tplKind) }}</span>
            <span class="lm-spacer" />
            <Btn v-if="canWrite" size="sm" variant="primary" @click="saveTemplate">{{ $t('es.template.save') }}</Btn>
          </div>
          <CodeEditor v-model="tplText" :readonly="!canWrite" height="calc(60vh / var(--app-zoom))" />
          <p v-if="tplErr" class="ferr">{{ tplErr }}</p>
        </div>
      </template>
    </div>
  </div>
</template>

<style scoped>
.es { display: flex; flex-direction: column; flex: 1; min-height: 0; height: 100%; min-width: 0; }
.ticon { color: var(--text-2); margin: 0 2px 0 4px; }
.title { font-weight: 500; font-size: 13px; min-width: 0; }
.subbar { flex: none; display: flex; align-items: center; gap: 8px; padding: 6px 12px; border-bottom: 1px solid var(--border); min-width: 0; flex-wrap: wrap; }
.seg-wrap { min-width: 0; overflow-x: auto; scrollbar-width: none; }
.seg-wrap::-webkit-scrollbar { display: none; }
.body { flex: 1; min-height: 0; overflow: auto; position: relative; }
.pane { padding: 12px 16px 40px; min-width: 0; display: flex; flex-direction: column; gap: 10px; }
.cap { display: flex; align-items: center; gap: 8px; font-size: 12.5px; color: var(--text-2); flex-wrap: wrap; }
.facts { display: grid; grid-template-columns: repeat(auto-fill, minmax(220px, 1fr)); gap: 0 16px; }
.fact { display: flex; justify-content: space-between; gap: 12px; padding: 6px 0; border-bottom: 1px solid var(--border); font-size: 13px; min-width: 0; }
.fact .v { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-align: right; }
.scroll-x { overflow-x: auto; border: 1px solid var(--border); border-radius: var(--radius-l); }
.chips { display: flex; flex-wrap: wrap; gap: 6px; }
.chip { border: 1px solid var(--border); border-radius: 12px; padding: 2px 10px; background: var(--bg); font-size: 12px; color: var(--text); }
.chip:hover { border-color: var(--accent); color: var(--accent); }
.link { border: 0; background: none; color: var(--accent); padding: 0; font-size: 13px; display: inline-flex; align-items: center; gap: 4px; }
.flt { max-width: 360px; color: var(--text-2); }
.fname { white-space: nowrap; display: flex; align-items: center; gap: 2px; }
.tw { border: 0; background: none; padding: 0; width: 16px; height: 16px; display: inline-flex; align-items: center; justify-content: center; color: var(--text-3); }
.tw-pad { display: inline-block; width: 16px; }
.multi { color: var(--text-2); font-style: italic; }
.ty { font-family: var(--font-mono); font-size: 12.5px; color: var(--cm-type); }
.params { max-width: 480px; color: var(--text-2); font-size: 12px; }
.meta { display: flex; flex-wrap: wrap; gap: 4px 14px; font-size: 12px; }
.json { border: 1px solid var(--border); border-radius: var(--radius-l); min-height: 200px; }
.box { border: 1px solid var(--border); border-radius: var(--radius-l); padding: 10px 12px; display: flex; flex-direction: column; gap: 8px; background: var(--bg-soft); }
.box-head { display: flex; align-items: center; gap: 4px; font-size: 13px; font-weight: 500; }
.box-foot { display: flex; justify-content: flex-end; gap: 8px; }
.frow { display: grid; grid-template-columns: minmax(140px, 1.2fr) minmax(110px, .8fr) minmax(140px, 1.6fr) auto; gap: 6px; align-items: center; }
.add-row { align-self: flex-start; }
.ferr { margin: 0; color: var(--danger); font-size: 12.5px; }
.inp { height: 30px; padding: 0 8px; border-radius: var(--radius-m); border: 1px solid var(--border-strong); background: var(--bg); outline: none; font-size: 13px; min-width: 0; color: var(--text); }
.inp:focus { border-color: var(--accent); box-shadow: 0 0 0 2px var(--accent-soft); }
.sfilter { max-width: 280px; height: 28px; }
.skey { white-space: nowrap; }
.sval { min-width: 220px; }
.sin { height: 26px; font-size: 12.5px; width: 100%; }
.sbadge { width: 1%; white-space: nowrap; }
tr.edited td { background: rgba(194, 124, 14, .08); }
.addset { display: grid; grid-template-columns: minmax(200px, 1.4fr) minmax(120px, 1fr) auto; gap: 6px; align-items: center; }
.r { text-align: right !important; }
.def { height: 100%; }
.err { margin: 16px; padding: 12px 14px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); display: flex; gap: 8px; align-items: flex-start; font-size: 13px; white-space: pre-wrap; }
@media (max-width: 760px) { .pane { padding: 10px 10px 40px; } .subbar { padding: 6px 10px; } .frow, .addset { grid-template-columns: 1fr; } }
</style>
