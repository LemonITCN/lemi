<script setup lang="ts">
// 通用账号页（MySQL 以外有账号能力的驱动）：按 GET /accounts 的元数据渲染——左侧账号列表，右侧选中账号的属性与授权 / 规则
// （GET /accounts/detail），列表操作（新建、一键只读账号）与行操作（授权、改口令、删除）按 fields 生成表单，
// 先 POST /accounts/plan 预览语句（口令已打码），确认后执行。只对连接管理者开放。
import { computed, reactive, ref, watch } from 'vue'
import type { Tab } from '@/modules/registry'
import Icon from '@/components/icons/Icon.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Btn from '@/components/ui/Btn.vue'
import Modal from '@/components/ui/Modal.vue'
import Menu, { type MenuItem } from '@/components/ui/Menu.vue'
import SqlView from '@/components/code/SqlView.vue'
import FieldsForm from '@/modules/notify/FieldsForm.vue'
import { api } from '@/api/client'
import { useConns, type FormField } from '@/stores/conns'
import { useTabs } from '@/stores/tabs'
import { useToast } from '@/stores/toast'
import { useUI } from '@/stores/ui'
import { hasCap, languageOf } from '@/lib/dialect'
import { confirmDialog } from '@/lib/confirm'
import { copyText } from '@/lib/cm'
import { formatCell, loc, type MonitorColumn } from '@/modules/monitor/generic'
import { errorText, i18n, isZh } from '@/i18n'

interface AccountOp { id: string; label: string; label_en: string; scope: 'list' | 'row'; danger?: boolean; fields?: FormField[] }
interface AccountsInfo { title: string; title_en: string; columns: MonitorColumn[]; key: string[]; ops: AccountOp[] }

const props = defineProps<{ tab: Tab; active: boolean }>()
const conns = useConns()
const tabs = useTabs()
const toast = useToast()
const ui = useUI()
const t = i18n.global.t

const conn = computed(() => conns.byId[props.tab.params.connectionId])
const supported = computed(() => hasCap(conn.value, 'users'))
const canManage = computed(() => conn.value?.access === 'manage')
const readOnlyConn = computed(() => !!conn.value?.read_only)
const isProd = computed(() => conn.value?.env === 'prod')
const cid = computed(() => String(props.tab.params.connectionId || ''))

// ---------- 列表 ----------
const info = ref<AccountsInfo | null>(null)
const accounts = ref<Record<string, any>[]>([])
const listLoading = ref(false)
const listError = ref('')
const q = ref('')
const selectedKey = ref<string>(String(props.tab.params.selected || ''))
const mobileDetail = ref(false)

const keyCols = computed(() => info.value?.key || [])
const keyOf = (a: Record<string, any>) => JSON.stringify(Object.fromEntries(keyCols.value.map((k) => [k, String(a[k] ?? '')])))
const nameOf = (a: Record<string, any>) => keyCols.value.map((k) => String(a[k] ?? '')).join('@')
const otherCols = computed(() => (info.value?.columns || []).filter((c) => !keyCols.value.includes(c.key)))
/** 列表第二行：其他列的值（布尔列为真时显示列名） */
const summaryOf = (a: Record<string, any>) => otherCols.value
  .map((c) => (a[c.key] === true ? loc({ label: c.label, label_en: c.label_en }) : a[c.key] === false || a[c.key] === null || a[c.key] === undefined || a[c.key] === '' ? '' : formatCell(c.kind, a[c.key])))
  .filter(Boolean).join(' · ')
/** 属性值：布尔为是 / 否 */
const cellText = (kind: string | undefined, v: unknown) => (typeof v === 'boolean' ? t(v ? 'common.yes' : 'common.no') : formatCell(kind, v))
const filtered = computed(() => {
  const s = q.value.trim().toLowerCase()
  return s ? accounts.value.filter((a) => JSON.stringify(a).toLowerCase().includes(s)) : accounts.value
})
const selected = computed(() => accounts.value.find((a) => keyOf(a) === selectedKey.value) || null)
const title = computed(() => (info.value ? (!isZh() && info.value.title_en) || info.value.title : t('dbusers.title')))

async function loadAccounts() {
  if (!conn.value) return
  listLoading.value = true
  listError.value = ''
  try {
    const r = await api.get(`/connections/${cid.value}/accounts`)
    info.value = r.info
    accounts.value = r.accounts || []
  } catch (e) {
    listError.value = errorText(e)
  } finally {
    listLoading.value = false
  }
}

watch(conn, (c) => { if (c && supported.value && canManage.value && !info.value && !listLoading.value) loadAccounts() }, { immediate: true })

function select(a: Record<string, any>) {
  selectedKey.value = keyOf(a)
  mobileDetail.value = true
}
watch(selectedKey, (k) => tabs.setParams(props.tab.id, { selected: k }))

// ---------- 详情 ----------
const detail = ref<{ language: string; lines: string[] } | null>(null)
const detailLoading = ref(false)
const detailError = ref('')
let detailSeq = 0

async function loadDetail() {
  detail.value = null
  detailError.value = ''
  if (!selected.value) return
  const n = ++detailSeq
  detailLoading.value = true
  try {
    const r = await api.get(`/connections/${cid.value}/accounts/detail?key=${encodeURIComponent(selectedKey.value)}`)
    if (n === detailSeq) detail.value = { language: r.language || '', lines: r.lines || [] }
  } catch (e) {
    if (n === detailSeq) detailError.value = errorText(e)
  } finally {
    if (n === detailSeq) detailLoading.value = false
  }
}
watch(() => selected.value && selectedKey.value, loadDetail, { immediate: true })
const detailText = computed(() => (detail.value?.lines || []).join('\n'))
const detailLang = computed(() => detail.value?.language || languageOf(conn.value))

// ---------- 操作：表单 → 预览 → 执行 ----------
const listOps = computed(() => (info.value?.ops || []).filter((o) => o.scope === 'list'))
const rowOps = computed(() => (info.value?.ops || []).filter((o) => o.scope === 'row'))
const dlg = reactive({ open: false, op: null as AccountOp | null, step: 'form' as 'form' | 'preview', statements: [] as string[], warnings: [] as string[], atomic: true,
  error: '', fieldErr: '', busy: false })
const values = ref<Record<string, any>>({})
const canExec = computed(() => canManage.value && !readOnlyConn.value)

function openOp(op: AccountOp) {
  const v: Record<string, any> = {}
  for (const f of op.fields || []) if (f.default !== undefined) v[f.key] = f.default
  values.value = v
  Object.assign(dlg, { open: true, op, step: op.fields?.length ? 'form' : 'preview', statements: [], warnings: [], atomic: true, error: '', fieldErr: '', busy: false })
  if (!op.fields?.length) preview()
}

/** 行操作自动带上选中账号的键 */
function params(): Record<string, any> {
  const p: Record<string, any> = {}
  if (dlg.op?.scope === 'row' && selected.value) for (const k of keyCols.value) p[k] = selected.value[k]
  return { ...p, ...values.value }
}

function check(): string {
  for (const f of dlg.op?.fields || []) {
    const v = values.value[f.key]
    if (f.required && (v === undefined || v === null || String(v).trim() === '')) return t('dbusers.err.field', { field: loc(f) })
  }
  return ''
}

async function preview() {
  const op = dlg.op
  if (!op) return
  dlg.fieldErr = op.fields?.length ? check() : ''
  if (dlg.fieldErr) return
  dlg.busy = true
  dlg.error = ''
  try {
    const r = await api.post(`/connections/${cid.value}/accounts/plan`, { op: op.id, params: params(), execute: false })
    Object.assign(dlg, { statements: r.statements || [], warnings: r.warnings || [], atomic: r.atomic !== false, step: 'preview' })
  } catch (e) {
    if (op.fields?.length) dlg.fieldErr = errorText(e)
    else { dlg.error = errorText(e); dlg.step = 'preview' }
  } finally {
    dlg.busy = false
  }
}

async function execute() {
  const op = dlg.op
  const c = conn.value
  if (!op || !c || !canExec.value) return
  if (isProd.value && !(await confirmDialog({ title: t('dbusers.prodTitle'), message: t('dbusers.prodHint', { name: c.name }), danger: true, okText: t('dbusers.execute') }))) return
  dlg.busy = true
  dlg.error = ''
  try {
    const r = await api.post(`/connections/${cid.value}/accounts/plan`, { op: op.id, params: params(), execute: true })
    if ((r.failed_at ?? -1) >= 0) {
      dlg.error = t('dbusers.stepFailed', { n: r.failed_at + 1, applied: r.applied ?? 0, err: r.error || '' })
      await loadAccounts()
      return
    }
    toast.success(t('dbusers.opDone', { op: loc(op) }))
    dlg.open = false
    // 执行结果（例如新建 API Key 的密钥）只在这里显示一次
    if (r.result && typeof r.result === 'object' && Object.keys(r.result).length) shown.value = r.result
    await loadAccounts()
    if (!selected.value) {
      selectedKey.value = ''
      mobileDetail.value = false
    } else loadDetail()
  } catch (e) {
    dlg.error = errorText(e)
  } finally {
    dlg.busy = false
  }
}

watch(() => dlg.open, (o) => { if (!o) values.value = {} })

/** 执行结果（PlanAccount 的 result，例如新建 API Key 的密钥），只显示这一次 */
const shown = ref<Record<string, unknown> | null>(null)
const shownRows = computed(() => Object.entries(shown.value || {}).map(([k, v]) => [k, typeof v === 'string' ? v : JSON.stringify(v)] as [string, string]))

async function copy(text: string) { if (await copyText(text)) toast.success(t('common.copied')) }

const detailMenu = computed<MenuItem[]>(() => {
  const items: MenuItem[] = rowOps.value.slice(1).filter((o) => !o.danger).map((o) => ({ label: loc(o), icon: 'edit', run: () => openOp(o) }))
  items.push({ label: t('dbusers.copyDetail'), icon: 'copy', disabled: !detailText.value, run: () => copy(detailText.value) })
  const danger = rowOps.value.slice(1).filter((o) => o.danger)
  if (danger.length) items.push({ separator: true }, ...danger.map((o) => ({ label: loc(o), icon: 'trash', danger: true, run: () => openOp(o) })))
  return items
})
const listMenu = computed<MenuItem[]>(() => listOps.value.map((o) => ({ label: loc(o), icon: 'plus', run: () => openOp(o) })))
const firstRowOp = computed(() => rowOps.value[0])
</script>

<template>
  <div class="ga">
    <div class="lm-toolbar">
      <Icon name="users" :size="16" class="ticon" />
      <span class="title lm-ellipsis">{{ conn?.name || '' }}</span>
      <span v-if="isProd" class="lm-badge danger">{{ $t('explorer.env.prod') }}</span>
      <span v-if="!ui.isMobile" class="lm-faint kind">{{ title }}</span>
      <span class="lm-spacer" />
      <template v-if="supported && canManage && info">
        <template v-if="!ui.isMobile">
          <Btn v-for="(o, i) in listOps" :key="o.id" size="sm" :variant="i === 0 ? 'secondary' : 'ghost'" :icon="i === 0 ? 'plus' : 'shield'" @click="openOp(o)">{{ loc(o) }}</Btn>
        </template>
        <Menu v-else-if="listOps.length" :items="listMenu" align="end"><IconBtn icon="plus" :size="17" :label="$t('common.create')" /></Menu>
        <IconBtn icon="refresh" :size="16" :label="$t('common.refresh')" :disabled="listLoading" @click="loadAccounts(); loadDetail()" />
      </template>
    </div>

    <div class="body">
      <div v-if="!conn" class="state"><span class="spin" /><p>{{ $t('common.loading') }}</p></div>
      <div v-else-if="!supported" class="state"><Icon name="users" :size="28" :stroke="1.3" /><p>{{ $t('dbusers.unsupported') }}</p></div>
      <div v-else-if="!canManage" class="state"><Icon name="lock" :size="28" :stroke="1.3" /><p>{{ $t('dbusers.needManage') }}</p></div>
      <div v-else class="split" :class="{ mobile: ui.isMobile, detail: mobileDetail }">
        <aside v-show="!ui.isMobile || !mobileDetail" class="list-pane">
          <div class="search"><Icon name="search" :size="14" /><input v-model="q" :placeholder="$t('dbusers.search')" spellcheck="false" /></div>
          <div class="list">
            <p v-if="listError" class="list-err">{{ listError }}</p>
            <p v-else-if="!info" class="lm-empty">{{ $t('common.loading') }}</p>
            <p v-else-if="!filtered.length" class="lm-empty">{{ accounts.length ? $t('dbusers.noMatch') : $t('dbusers.noUsers') }}</p>
            <button v-for="a in filtered" :key="keyOf(a)" type="button" class="user-row" :class="{ on: keyOf(a) === selectedKey }" @click="select(a)">
              <span class="name">
                <b class="lm-ellipsis">{{ nameOf(a) || $t('dbusers.anonymous') }}</b>
                <span v-if="summaryOf(a)" class="sub lm-faint lm-ellipsis">{{ summaryOf(a) }}</span>
              </span>
              <Icon v-if="ui.isMobile" name="chevron-right" :size="15" class="lm-faint" />
            </button>
          </div>
          <div v-if="info" class="list-foot lm-faint">{{ $t('dbusers.count', { n: accounts.length }) }}</div>
        </aside>

        <section v-show="!ui.isMobile || mobileDetail" class="detail-pane">
          <div v-if="!selected" class="state"><Icon name="user" :size="28" :stroke="1.3" /><p>{{ $t('dbusers.pick') }}</p></div>
          <template v-else>
            <div class="d-head">
              <IconBtn v-if="ui.isMobile" icon="chevron-left" :size="18" :label="$t('common.back')" @click="mobileDetail = false" />
              <div class="who"><div class="acct lm-mono lm-ellipsis" :title="nameOf(selected)">{{ nameOf(selected) }}</div></div>
              <div class="d-acts">
                <Btn v-if="firstRowOp" size="sm" :variant="firstRowOp.danger ? 'danger' : 'secondary'" @click="openOp(firstRowOp)">{{ loc(firstRowOp) }}</Btn>
                <Menu :items="detailMenu" align="end"><IconBtn icon="more" :size="16" :label="$t('common.more')" /></Menu>
              </div>
            </div>
            <div class="props">
              <div v-for="c in info?.columns || []" :key="c.key" class="prop"><span class="lm-faint k">{{ loc({ label: c.label, label_en: c.label_en }) }}</span><span class="v">{{ cellText(c.kind, selected[c.key]) }}</span></div>
            </div>
            <div class="grants">
              <div class="g-head"><span>{{ $t('dbusers.detail') }}</span><IconBtn icon="refresh" :size="14" :label="$t('common.refresh')" :disabled="detailLoading" @click="loadDetail" /></div>
              <p v-if="detailError" class="list-err">{{ detailError }}</p>
              <p v-else-if="detailLoading && !detail" class="lm-empty">{{ $t('common.loading') }}</p>
              <p v-else-if="!detailText" class="lm-empty">{{ $t('dbusers.noDetail') }}</p>
              <SqlView v-else :key="detailLang" :code="detailText" :lang="detailLang" :line-numbers="false" wrap />
            </div>
          </template>
        </section>
      </div>
    </div>

    <Modal v-model:open="dlg.open" :title="dlg.op ? loc(dlg.op) : ''" :width="520">
      <div v-if="dlg.step === 'form'" class="form">
        <FieldsForm :fields="dlg.op?.fields || []" v-model:config="values" kept-text="" clear-text="" />
        <p v-if="dlg.fieldErr" class="err" role="alert">{{ dlg.fieldErr }}</p>
      </div>
      <div v-else class="preview">
        <p v-if="dlg.busy && !dlg.statements.length && !dlg.error" class="lm-empty">{{ $t('common.loading') }}</p>
        <p v-for="(w, i) in dlg.warnings" :key="i" class="warn-line"><Icon name="warning" :size="14" />{{ w }}</p>
        <p v-if="!dlg.atomic && dlg.statements.length > 1" class="warn-line"><Icon name="warning" :size="14" />{{ $t('table.nonAtomic') }}</p>
        <SqlView v-if="dlg.statements.length" :code="dlg.statements.join('\n')" :lang="languageOf(conn)" :line-numbers="false" wrap max-height="calc(40vh / var(--app-zoom))" />
        <p v-if="!canExec" class="note"><Icon name="info" :size="14" />{{ readOnlyConn ? $t('dbusers.readOnlyConn') : $t('dbusers.needManage') }}</p>
        <p v-if="dlg.error" class="err" role="alert">{{ dlg.error }}</p>
      </div>
      <template #footer>
        <template v-if="dlg.step === 'form'">
          <Btn @click="dlg.open = false">{{ $t('common.cancel') }}</Btn>
          <Btn variant="primary" :loading="dlg.busy" @click="preview">{{ $t('dbusers.previewSql') }}</Btn>
        </template>
        <template v-else>
          <Btn v-if="dlg.op?.fields?.length" variant="ghost" icon="chevron-left" @click="dlg.step = 'form'; dlg.error = ''">{{ $t('common.back') }}</Btn>
          <span class="lm-spacer" />
          <Btn @click="dlg.open = false">{{ $t('common.cancel') }}</Btn>
          <Btn v-if="canExec && dlg.statements.length" :variant="dlg.op?.danger || isProd ? 'danger' : 'primary'" icon="play" :loading="dlg.busy" @click="execute">{{ $t('dbusers.execute') }}</Btn>
        </template>
      </template>
    </Modal>

    <Modal :open="!!shown" :title="$t('dbusers.resultTitle')" :width="560" @update:open="(v: boolean) => !v && (shown = null)">
      <p class="warn-line"><Icon name="warning" :size="14" />{{ $t('dbusers.resultHint') }}</p>
      <div class="result">
        <template v-for="[k, v] in shownRows" :key="k">
          <span class="lm-faint">{{ k }}</span>
          <code class="lm-mono">{{ v }}</code>
          <IconBtn icon="copy" :size="14" :label="$t('common.copy')" @click="copy(v)" />
        </template>
      </div>
      <template #footer>
        <Btn variant="primary" @click="shown = null">{{ $t('common.done') }}</Btn>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.ga { display: flex; flex-direction: column; flex: 1; min-height: 0; height: 100%; min-width: 0; }
.ticon { color: var(--text-2); margin: 0 2px 0 4px; }
.title { font-weight: 500; font-size: 13px; min-width: 0; }
.kind { font-size: 12px; white-space: nowrap; }
.body { flex: 1; min-height: 0; position: relative; }
.split { position: absolute; inset: 0; display: flex; min-width: 0; }
.list-pane { width: 300px; flex: none; border-right: 1px solid var(--border); display: flex; flex-direction: column; min-height: 0; }
.split.mobile .list-pane { width: 100%; border-right: 0; }
.search { display: flex; align-items: center; gap: 6px; height: 30px; margin: 8px; padding: 0 8px; border: 1px solid var(--border-strong); border-radius: var(--radius-m); color: var(--text-3); flex: none; }
.search:focus-within { border-color: var(--accent); box-shadow: 0 0 0 2px var(--accent-soft); }
.search input { flex: 1; min-width: 0; border: 0; outline: none; background: transparent; font-size: 13px; color: var(--text); }
.list { flex: 1; min-height: 0; overflow: auto; padding: 0 6px 6px; }
.list-err { margin: 8px; font-size: 12.5px; color: var(--danger); word-break: break-word; }
.user-row { display: flex; align-items: center; gap: 6px; width: 100%; min-height: 32px; padding: 4px 8px; border: 0; border-radius: var(--radius-m); background: transparent; text-align: left; color: var(--text); font-size: 13px; }
.split.mobile .user-row { min-height: 44px; }
.user-row:hover { background: var(--bg-hover); }
.user-row.on { background: var(--bg-active); }
.name { flex: 1; min-width: 0; display: flex; flex-direction: column; }
.name b { font-weight: 500; }
.sub { font-size: 11.5px; }
.list-foot { flex: none; font-size: 12px; padding: 6px 14px; border-top: 1px solid var(--border); }
.detail-pane { flex: 1; min-width: 0; display: flex; flex-direction: column; min-height: 0; overflow: auto; position: relative; }
.d-head { display: flex; align-items: center; gap: 10px; padding: 12px 16px; border-bottom: 1px solid var(--border); flex-wrap: wrap; }
.who { flex: 1; min-width: 0; }
.acct { font-size: 14px; font-weight: 500; }
.d-acts { display: flex; align-items: center; gap: 6px; }
.props { display: grid; grid-template-columns: repeat(auto-fill, minmax(240px, 1fr)); gap: 0 16px; padding: 10px 16px 0; }
.prop { display: flex; justify-content: space-between; gap: 12px; padding: 5px 0; border-bottom: 1px solid var(--border); font-size: 13px; min-width: 0; }
.prop .k { flex: none; }
.prop .v { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-align: right; }
.grants { padding: 12px 16px 24px; display: flex; flex-direction: column; gap: 8px; min-width: 0; }
.g-head { display: flex; align-items: center; justify-content: space-between; font-size: 12.5px; font-weight: 500; color: var(--text-2); }
.state { position: absolute; inset: 0; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 10px; color: var(--text-3); padding: 24px; text-align: center; }
.state p { margin: 0; font-size: 13px; max-width: 420px; }
.spin { width: 18px; height: 18px; border-radius: 50%; border: 2px solid var(--border-strong); border-right-color: transparent; animation: spin .7s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
.form { display: flex; flex-direction: column; gap: 14px; }
.preview { display: flex; flex-direction: column; gap: 10px; }
.note { display: flex; align-items: flex-start; gap: 6px; margin: 0; font-size: 12.5px; color: var(--text-2); line-height: 1.5; }
.note .lm-icon, .warn-line .lm-icon { margin-top: 2px; flex: none; }
.warn-line { display: flex; align-items: flex-start; gap: 6px; margin: 0; font-size: 13px; color: var(--warning); line-height: 1.5; }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; white-space: pre-wrap; }
.result { display: grid; grid-template-columns: auto 1fr auto; gap: 8px 10px; align-items: center; margin-top: 10px; font-size: 13px; }
.result code { word-break: break-all; user-select: all; padding: 4px 6px; border-radius: 4px; background: var(--bg-sunken); }
@media (max-width: 760px) { .d-head { padding: 10px 10px; } .grants { padding: 10px 10px 24px; } .props { padding: 8px 10px 0; } }
</style>
