<script setup lang="ts">
// 还原向导：选目标连接与读取的存储目标 → 库名映射 → 预检（目标非空要输入库名确认）→ 执行（实时进度）→ 结果。
// Elasticsearch：映射按索引、数据流与别名逐个填写，预检按对象列出，已有的同名对象统一输入连接名确认（esrestore.ts）。
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Btn from '@/components/ui/Btn.vue'
import Icon from '@/components/icons/Icon.vue'
import InfoTip from '@/components/ui/InfoTip.vue'
import ProgressBar from './ProgressBar.vue'
import { api, ApiError } from '@/api/client'
import { useSession } from '@/stores/session'
import { useConns } from '@/stores/conns'
import { errorText, i18n, isZh } from '@/i18n'
import { dbLabel, live, onProgress, type Run, type Target } from './api'
import { esItemOf, esMappable, type EsKind } from './esrestore'

const open = defineModel<boolean>('open', { default: false })
const props = defineProps<{ run: Run; targets: Target[]; defaultConn?: string }>()
const emit = defineEmits<{ done: [] }>()
const session = useSession()
const conns = useConns()
const t = i18n.global.t

interface Item { source: string; target: string; exists: boolean; tables: number; need_confirm: boolean; confirm_text?: string }
const step = ref(1)
const connId = ref('')
const source = ref('')
const method = ref('')
const mapping = ref<Record<string, string>>({})
const items = ref<Item[]>([])
const confirm = ref<Record<string, string>>({})
const checking = ref(false)
const err = ref('')
const rec = ref<any>(null)
const starting = ref(false)
const ws = computed(() => session.current?.id || '')

const choices = computed(() => conns.list.filter((c) => c.driver === props.run.driver && !c.read_only && (c.access === 'write' || c.access === 'manage')))
const okFiles = computed(() => (props.run.files || []).filter((f) => f.status === 'ok'))
const isMySQL = computed(() => props.run.driver === 'mysql')
const isPg = computed(() => props.run.driver === 'postgres')
const isMongo = computed(() => props.run.driver === 'mongodb')
const isRedis = computed(() => props.run.driver === 'redis')
const isES = computed(() => props.run.driver === 'elasticsearch')
/** Elasticsearch：能改名的对象（取自备份清单）与类型 */
const esObjs = computed(() => (isES.value ? esMappable(props.run.manifest) : []))
const esKinds = computed(() => Object.fromEntries(esObjs.value.map((o) => [o.name, o.kind])) as Record<string, EsKind>)
const esKindLabel = (k: EsKind) => ({ index: t('es.st.kind.index'), data_stream: t('es.st.kind.datastream'), alias: t('es.st.kind.alias'),
  component_template: t('es.template.component_template'), index_template: t('es.template.index_template'), template: t('es.template.legacy_template') })[k]
/** Elasticsearch：已有同名对象时统一输入一次连接名 */
const esConfirm = ref('')

/** 这种备份的还原方式：取自 GET /backups/methods（目标连接）里与备份方式同名的一项；取不到时为 null，按内置规则 */
interface RestoreMethod { id: string; name: string; name_en: string; available: boolean; reason?: string; rename: boolean }
const serverRestores = ref<RestoreMethod[] | null>(null)
const restoreInfo = (id: string) => serverRestores.value?.find((m) => m.id === id)
/** 内置规则：能改库名（MySQL、MongoDB）/ 模式名（PostgreSQL）/ 逻辑库号（Redis）还原；pg_dump 的备份用 psql 还原时不能改名 */
const fallbackOptions = computed(() => {
  if (props.run.method === 'mysqldump') return ['mysql', 'lemi']
  if (props.run.method === 'pg_dump') return ['psql', 'lemi']
  if (props.run.method === 'mongodump') return ['mongorestore', 'lemi']
  if (props.run.method === 'sqlite_file') return ['sqlite_file']
  if (props.run.method === 'commands') return ['commands']
  return ['lemi']
})
const methodOptions = computed(() => serverRestores.value ? serverRestores.value.map((m) => m.id) : fallbackOptions.value)
/** 能否改名：服务端按各驱动的声明给出 rename */
const canMap = computed(() => {
  const s = restoreInfo(method.value)
  if (s) return s.rename
  return isMySQL.value || isMongo.value || isRedis.value || isES.value || (isPg.value && method.value === 'lemi')
})
const builtinLabels = computed<Record<string, string>>(() => ({ mysql: t('backup.restore.methodMysql'), psql: t('backup.restore.methodPsql'), mongorestore: t('backup.restore.methodMongorestore'),
  lemi: t('backup.restore.methodLemi'), sqlite_file: t('backup.restore.methodFile'), commands: t('backup.restore.methodCommands') }))
const methodLabel = (m: string) => {
  const s = restoreInfo(m)
  return (s && (isZh() ? s.name : s.name_en || s.name)) || builtinLabels.value[m] || m
}
/** 默认的还原方式：第一个在本平台可用的 */
const defaultMethod = () => serverRestores.value?.find((m) => m.available)?.id || methodOptions.value[0]

async function loadRestoreMethods() {
  const conn = connId.value
  serverRestores.value = null
  if (conn) {
    try {
      const r = await api.get(`/workspaces/${ws.value}/backups/methods?connection=${encodeURIComponent(conn)}`)
      const m = (r.methods || []).find((x: { id: string }) => x.id === props.run.method)
      if (conn === connId.value && Array.isArray(m?.restore_methods) && m.restore_methods.length) serverRestores.value = m.restore_methods
    } catch { /* 取不到时按内置规则 */ }
  }
  if (!methodOptions.value.includes(method.value) || restoreInfo(method.value)?.available === false) method.value = defaultMethod()
}

watch(open, (o) => {
  if (!o) return
  step.value = 1
  connId.value = props.defaultConn && choices.value.some((c) => c.id === props.defaultConn) ? props.defaultConn : choices.value[0]?.id || ''
  source.value = ''
  serverRestores.value = null
  method.value = fallbackOptions.value[0]
  mapping.value = isES.value ? Object.fromEntries(esObjs.value.map((o) => [o.name, o.name])) : Object.fromEntries(props.run.databases.map((d) => [d, d]))
  items.value = []
  confirm.value = {}
  esConfirm.value = ''
  err.value = ''
  rec.value = null
  loadRestoreMethods()
}, { immediate: true })
// 换了目标连接：重新取还原方式
watch(connId, (n, o) => { if (open.value && o !== undefined && n !== o) loadRestoreMethods() })

function body() {
  const c = isES.value ? Object.fromEntries(esPending.value.map((it) => [it.target, esConfirm.value.trim()])) : confirm.value
  return { connection_id: connId.value, database_map: canMap.value ? mapping.value : {}, method: method.value, target_id: source.value, confirm: c }
}
async function precheck() {
  checking.value = true
  err.value = ''
  try {
    const r = await api.post(`/workspaces/${ws.value}/backups/runs/${props.run.id}/restore/precheck`, body())
    items.value = r.items || []
    if (r.method_error) err.value = r.method_error
    step.value = 2
  } catch (e) { err.value = errorText(e) } finally { checking.value = false }
}
const esPending = computed(() => items.value.filter((it) => it.need_confirm))
/** Elasticsearch 的预检条目：要确认的排在前面 */
const esItems = computed(() => [...items.value].sort((a, b) => Number(b.need_confirm) - Number(a.need_confirm)))
const confirmed = computed(() => isES.value
  ? esPending.value.every((it) => esConfirm.value.trim() === it.confirm_text)
  : items.value.every((it) => !it.need_confirm || (confirm.value[it.target] || '').trim() === it.confirm_text))

async function start() {
  starting.value = true
  err.value = ''
  try {
    rec.value = await api.post(`/workspaces/${ws.value}/backups/runs/${props.run.id}/restore`, body())
    step.value = 3
  } catch (e) {
    if (e instanceof ApiError && e.code === 'restore_confirm_required' && Array.isArray(e.extra)) items.value = e.extra
    err.value = errorText(e)
  } finally { starting.value = false }
}
const prog = computed(() => (rec.value ? live[rec.value.id] : undefined))
const off = onProgress(async (p) => {
  if (rec.value && p.id === rec.value.id && p.done) {
    try { rec.value = await api.get(`/workspaces/${ws.value}/backups/restores/${rec.value.id}`) } catch { /* 留着进度里的状态 */ }
    emit('done')
  }
})
onBeforeUnmount(off)
const finished = computed(() => rec.value && rec.value.status !== 'running')
const importRes = computed(() => rec.value?.result?.import || null)
async function cancelRestore() {
  try { await api.post(`/workspaces/${ws.value}/backups/tasks/${rec.value.id}/cancel`) } catch (e) { err.value = errorText(e) }
}
</script>

<template>
  <Modal v-model:open="open" :title="$t('backup.restore.title')" :width="640">
    <div class="steps">
      <span v-for="n in [1, 2, 3]" :key="n" class="st" :class="{ on: step === n, done: step > n }"><b>{{ n }}</b>{{ $t('backup.restore.step.' + n) }}</span>
    </div>

    <div v-if="step === 1" class="lm-form">
      <div class="lm-field full">
        <span class="lm-label">{{ $t('backup.restore.target') }}<InfoTip :width="280" :text="$t('backup.restore.targetHelp')" /></span>
        <select v-model="connId" class="lm-select">
          <option v-for="c in choices" :key="c.id" :value="c.id">{{ c.name }}<template v-if="c.env === 'prod'"> · PROD</template></option>
        </select>
        <div v-if="!choices.length" class="hint">{{ $t('backup.restore.noTarget') }}</div>
      </div>
      <div v-if="okFiles.length > 1" class="lm-field">
        <span class="lm-label">{{ $t('backup.restore.source') }}</span>
        <select v-model="source" class="lm-select">
          <option value="">{{ $t('backup.restore.auto') }}</option>
          <option v-for="f in okFiles" :key="f.target_id" :value="f.target_id">{{ targets.find((x) => x.id === f.target_id)?.name || f.target_id }}</option>
        </select>
      </div>
      <div class="lm-field">
        <span class="lm-label">{{ $t('backup.restore.method') }}</span>
        <select v-model="method" class="lm-select" :disabled="methodOptions.length < 2">
          <option v-for="m in methodOptions" :key="m" :value="m" :disabled="restoreInfo(m)?.available === false" :title="restoreInfo(m)?.reason || undefined">{{ methodLabel(m) }}</option>
        </select>
      </div>
      <div v-if="canMap && isES && esObjs.length" class="lm-field full">
        <span class="lm-label">{{ $t('backup.restore.mappingEs') }}<InfoTip :width="320" :text="$t('backup.restore.mappingHelpEs')" /></span>
        <div class="map es">
          <div v-for="o in esObjs" :key="o.name" class="mr">
            <span class="esrc"><span class="kind">{{ esKindLabel(o.kind) }}</span><span class="lm-mono lm-ellipsis">{{ o.name }}</span></span>
            <Icon name="arrow-right" :size="14" class="ar" />
            <input v-model="mapping[o.name]" class="lm-select lm-mono" spellcheck="false" />
          </div>
        </div>
      </div>
      <div v-else-if="canMap && !isES" class="lm-field full">
        <span class="lm-label">{{ isPg ? $t('backup.restore.mappingPg') : $t('backup.restore.mapping') }}<InfoTip :width="300" :text="isPg ? $t('backup.restore.mappingHelpPg') : $t('backup.restore.mappingHelp')" /></span>
        <div class="map">
          <div v-for="d in run.databases" :key="d" class="mr">
            <span class="lm-mono lm-ellipsis src">{{ dbLabel(run.driver, d) }}</span>
            <Icon name="arrow-right" :size="14" class="ar" />
            <input v-model="mapping[d]" class="lm-select lm-mono" spellcheck="false" />
          </div>
        </div>
      </div>
      <p v-else-if="!canMap" class="full hint">{{ method === 'sqlite_file' ? $t('backup.restore.sqliteReplace') : $t('backup.restore.noRename') }}</p>
    </div>

    <div v-else-if="step === 2 && isES" class="pc">
      <div class="eslist">
        <div v-for="it in esItems" :key="it.source" class="er" :class="{ warn: it.need_confirm }">
          <Icon :name="it.need_confirm ? 'warning' : 'success'" :size="14" />
          <span class="kind">{{ esKindLabel(esItemOf(it.source, esKinds).kind) }}</span>
          <span class="lm-mono lm-ellipsis nm">{{ esItemOf(it.target, esKinds).name }}<span v-if="it.source !== it.target" class="lm-faint"> ← {{ it.source }}</span></span>
          <span class="lm-faint st">{{ !it.exists ? $t('backup.restore.notExists') : it.tables ? $t('backup.restore.docs', { n: it.tables.toLocaleString() }) : $t('backup.restore.exists') }}</span>
        </div>
      </div>
      <template v-if="esPending.length">
        <p class="cm">{{ $t('backup.restore.esConfirm', { n: esPending.length, name: esPending[0].confirm_text }) }}</p>
        <input v-model="esConfirm" class="lm-select lm-mono" :placeholder="$t('backup.restore.confirmPh', { name: esPending[0].confirm_text })" spellcheck="false" autocomplete="off" />
      </template>
    </div>

    <div v-else-if="step === 2" class="pc">
      <div v-for="it in items" :key="it.target" class="item" :class="{ warn: it.need_confirm }">
        <div class="ih">
          <Icon :name="it.need_confirm ? 'warning' : 'success'" :size="15" />
          <span class="lm-mono">{{ isMySQL || isPg || isMongo || isRedis ? dbLabel(run.driver, it.target) : conns.byId[connId]?.name }}</span>
          <span class="lm-faint">{{ !it.exists ? $t('backup.restore.notExists') : it.tables ? $t('backup.restore.tables', { n: it.tables }) : $t('backup.restore.empty') }}</span>
        </div>
        <template v-if="it.need_confirm">
          <p class="cm">{{ isMySQL || isPg || isMongo || isRedis ? $t('backup.restore.needConfirm', { name: it.confirm_text }) : $t('backup.restore.sqliteConfirm', { name: it.confirm_text }) }}</p>
          <input v-model="confirm[it.target]" class="lm-select lm-mono" :placeholder="$t('backup.restore.confirmPh', { name: it.confirm_text })" spellcheck="false" autocomplete="off" />
        </template>
      </div>
    </div>

    <div v-else class="run">
      <ProgressBar v-if="prog && !finished" :p="prog" />
      <div v-else-if="!finished" class="lm-muted">{{ $t('backup.restore.running') }}</div>
      <div v-if="finished" class="res" :class="rec.status === 'success' ? 'ok' : 'bad'">
        <Icon :name="rec.status === 'success' ? 'success' : 'error'" :size="18" />
        <div>
          <div class="rt">{{ rec.status === 'success' ? $t('backup.restore.done') : $t('backup.restore.failed') }}</div>
          <div v-if="rec.error" class="re">{{ rec.error }}</div>
          <div v-if="importRes" class="lm-faint">{{ $t('backup.restore.statements', { n: importRes.Statements ?? importRes.statements ?? 0 }) }}<template v-if="(importRes.Errors ?? importRes.errors)"> · {{ $t('backup.restore.errors', { n: importRes.Errors ?? importRes.errors }) }}</template></div>
          <div v-if="rec.result?.previous_file" class="lm-faint">{{ $t('backup.restore.previous', { f: rec.result.previous_file }) }}</div>
        </div>
      </div>
    </div>

    <div v-if="err" class="err"><Icon name="error" :size="14" />{{ err }}</div>

    <template #footer>
      <Btn v-if="step === 2" variant="ghost" @click="step = 1">{{ $t('backup.restore.back') }}</Btn>
      <span class="lm-spacer" />
      <template v-if="step === 1">
        <Btn variant="ghost" @click="open = false">{{ $t('common.cancel') }}</Btn>
        <Btn variant="primary" :loading="checking" :disabled="!connId" @click="precheck">{{ $t('backup.restore.precheck') }}</Btn>
      </template>
      <template v-else-if="step === 2">
        <Btn variant="primary" :loading="starting" :disabled="!confirmed" @click="start">{{ $t('backup.restore.start') }}</Btn>
      </template>
      <template v-else>
        <Btn v-if="!finished" icon="stop" @click="cancelRestore">{{ $t('backup.cancel') }}</Btn>
        <Btn v-else variant="primary" @click="open = false">{{ $t('common.done') }}</Btn>
      </template>
    </template>
  </Modal>
</template>

<style scoped>
.steps { display: flex; gap: 16px; margin-bottom: 18px; font-size: 12.5px; color: var(--text-3); }
.st { display: inline-flex; align-items: center; gap: 6px; }
.st b { width: 20px; height: 20px; border-radius: 50%; display: inline-flex; align-items: center; justify-content: center; font-size: 11px; background: var(--bg-active); color: var(--text-2); font-weight: 600; }
.st.on { color: var(--text); font-weight: 500; }
.st.on b { background: var(--accent); color: #fff; }
.st.done b { background: var(--accent-soft); color: var(--accent); }
.hint { font-size: 12.5px; color: var(--text-3); margin: 6px 0 0; }
.map { display: flex; flex-direction: column; gap: 6px; }
.mr { display: grid; grid-template-columns: minmax(0, 1fr) 20px minmax(0, 1.2fr); align-items: center; gap: 8px; }
.src { font-size: 12.5px; }
.map.es { max-height: 300px; overflow: auto; padding-right: 2px; }
.esrc { display: flex; align-items: center; gap: 6px; min-width: 0; font-size: 12.5px; }
.kind { flex: none; font-size: 11px; line-height: 17px; padding: 0 5px; border: 1px solid var(--border); border-radius: 4px; color: var(--text-3); }
.eslist { display: flex; flex-direction: column; max-height: 340px; overflow: auto; border: 1px solid var(--border); border-radius: var(--radius-m); }
.er { display: flex; align-items: center; gap: 8px; padding: 6px 10px; font-size: 12.5px; border-top: 1px solid var(--border); }
.er:first-child { border-top: none; }
.er.warn { background: rgba(194, 124, 14, .06); }
.er :deep(svg) { flex: none; color: var(--success); }
.er.warn :deep(svg) { color: var(--warning); }
.er .nm { flex: 1; min-width: 0; }
.er .st { flex: none; }
.ar { color: var(--text-3); }
.pc { display: flex; flex-direction: column; gap: 8px; }
.item { border: 1px solid var(--border); border-radius: var(--radius-m); padding: 10px 12px; }
.item.warn { border-color: var(--warning); background: rgba(194, 124, 14, .06); }
.ih { display: flex; align-items: center; gap: 8px; font-size: 13px; flex-wrap: wrap; }
.item:not(.warn) .ih :deep(svg) { color: var(--success); }
.item.warn .ih :deep(svg) { color: var(--warning); }
.cm { margin: 8px 0; font-size: 12.5px; color: var(--text-2); }
.run { min-height: 60px; }
.res { display: flex; gap: 10px; align-items: flex-start; padding: 12px; border-radius: var(--radius-m); font-size: 13px; }
.res.ok { background: rgba(47, 138, 91, .08); }
.res.ok > :first-child { color: var(--success); }
.res.bad { background: var(--danger-bg); }
.res.bad > :first-child { color: var(--danger); }
.rt { font-weight: 600; margin-bottom: 2px; }
.re { color: var(--danger); word-break: break-word; }
.err { margin-top: 12px; display: flex; gap: 6px; align-items: flex-start; font-size: 12.5px; color: var(--danger); background: var(--danger-bg); padding: 8px 10px; border-radius: var(--radius-m); word-break: break-word; }
@media (max-width: 760px) { .steps { gap: 10px; } }
</style>
