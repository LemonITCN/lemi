<script setup lang="ts">
// 通用监控的表格分区（会话、大小排行、慢查询…）：按列的 kind 格式化与对齐，文字筛选，按 refresh_sec 自动刷新（标签不活动时暂停）；
// 有行动作（取消、断开）时连接管理者可以逐行执行，危险动作先确认。手机上每行显示成卡片。
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type { Tab } from '@/modules/registry'
import IconBtn from '@/components/ui/IconBtn.vue'
import Icon from '@/components/icons/Icon.vue'
import Menu, { type MenuItem } from '@/components/ui/Menu.vue'
import { useTabs } from '@/stores/tabs'
import { useToast } from '@/stores/toast'
import { confirmDialog } from '@/lib/confirm'
import { errorText, i18n } from '@/i18n'
import { formatClock } from './format'
import { fetchSection, formatCell, loc, numericColumn, runMonitorAction, type MonitorColumn, type MonitorSection } from './generic'

const props = defineProps<{ tab: Tab; connId: string; connName: string; section: MonitorSection; active: boolean; canManage: boolean; prod: boolean; mobile: boolean }>()
const tabs = useTabs()
const toast = useToast()
const t = i18n.global.t

const columns = ref<MonitorColumn[]>([])
const rows = ref<Record<string, any>[]>([])
const updatedAt = ref(0)
const error = ref('')
const loading = ref(false)
const loaded = ref(false)
const filter = ref('')
const pkey = 'interval:' + props.section.id
const interval = ref<string>(String(props.tab.params[pkey] ?? props.section.refresh_sec ?? 0))
let timer: ReturnType<typeof setTimeout> | undefined
let alive = true

watch(interval, (i) => tabs.setParams(props.tab.id, { [pkey]: i }))

async function load() {
  clearTimeout(timer)
  if (!alive || loading.value) return
  loading.value = true
  try {
    const r = await fetchSection(props.connId, props.section.id)
    if (!alive) return
    columns.value = r.data?.columns || []
    rows.value = r.data?.rows || []
    updatedAt.value = r.at
    error.value = ''
    loaded.value = true
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
  schedule()
}

function schedule() {
  clearTimeout(timer)
  const s = Number(interval.value)
  if (alive && props.active && s > 0) timer = setTimeout(load, s * 1000)
}

watch(() => props.active, (a) => { if (a) load(); else clearTimeout(timer) }, { immediate: true })
watch(interval, () => schedule())
onBeforeUnmount(() => { alive = false; clearTimeout(timer) })

const intervals = computed(() => {
  const list = ['0', '2', '5', '10']
  const def = String(props.section.refresh_sec || 0)
  if (!list.includes(def)) list.push(def)
  return list.sort((a, b) => Number(a) - Number(b)).map((v) => ({ value: v, label: v === '0' ? t('monitor.off') : v + 's' }))
})

const shown = computed(() => {
  const q = filter.value.trim().toLowerCase()
  if (!q) return rows.value
  return rows.value.filter((r) => columns.value.some((c) => String(r[c.key] ?? '').toLowerCase().includes(q)))
})

const actions = computed(() => (props.canManage ? props.section.actions || [] : []))
const rowId = (r: Record<string, any>) => String(r[props.section.row_key || ''] ?? '')

async function act(r: Record<string, any>, a: { id: string; label: string; label_en: string; danger?: boolean }) {
  const id = rowId(r)
  const lines = [t('monitor.actionHint', { action: loc(a), id })]
  if (props.prod) lines.push(t('monitor.prodWarn', { name: props.connName }))
  if (!(await confirmDialog({ title: t('monitor.actionTitle', { action: loc(a), id }), message: lines.join('\n\n'), danger: !!a.danger, okText: loc(a) }))) return
  try {
    await runMonitorAction(props.connId, props.section.id, a.id, id)
    toast.success(t('monitor.actionDone', { action: loc(a), id }))
    load()
  } catch (e) {
    toast.error(errorText(e))
  }
}

function menu(r: Record<string, any>): MenuItem[] {
  return actions.value.map((a) => ({ label: loc(a), icon: a.danger ? 'close' : 'play', danger: !!a.danger, run: () => act(r, a) }))
}

const title = (c: MonitorColumn) => loc({ label: c.label, label_en: c.label_en })
</script>

<template>
  <div class="gt">
    <div class="bar">
      <div class="search"><Icon name="search" :size="14" /><input v-model="filter" :placeholder="$t('common.search')" spellcheck="false" /></div>
      <span class="lm-spacer" />
      <label class="iv"><Icon name="clock" :size="14" />
        <select v-model="interval" class="iv-sel" :aria-label="$t('monitor.autoRefresh')"><option v-for="o in intervals" :key="o.value" :value="o.value">{{ o.label }}</option></select>
      </label>
      <span v-if="updatedAt" class="lm-faint upd">{{ formatClock(updatedAt) }}</span>
      <IconBtn icon="refresh" :size="16" :label="$t('common.refresh')" :disabled="loading" @click="load" />
    </div>
    <p v-if="error" class="err" role="alert">{{ error }}</p>
    <div v-if="!loaded && !error" class="lm-empty">{{ $t('common.loading') }}</div>
    <div v-else-if="loaded && !shown.length" class="lm-empty">{{ rows.length ? $t('monitor.noMatch') : $t('common.empty') }}</div>
    <template v-else-if="shown.length">
      <div class="count lm-faint">{{ $t('monitor.rowCount', { n: shown.length, total: rows.length }) }}</div>
      <div v-if="!mobile" class="scroll-x">
        <table class="lm-table">
          <thead><tr><th v-for="c in columns" :key="c.key" :class="{ r: numericColumn(c.kind) }">{{ title(c) }}</th><th v-if="actions.length" class="w-act" /></tr></thead>
          <tbody>
            <tr v-for="(r, i) in shown" :key="rowId(r) || i">
              <td v-for="c in columns" :key="c.key" :class="{ r: numericColumn(c.kind), num: numericColumn(c.kind), wrap: c.kind === 'text', 'lm-mono': c.kind === 'text' }">{{ formatCell(c.kind, r[c.key]) }}</td>
              <td v-if="actions.length" class="w-act"><Menu :items="menu(r)" align="end"><IconBtn icon="more" :size="15" :label="$t('common.more')" /></Menu></td>
            </tr>
          </tbody>
        </table>
      </div>
      <div v-else class="cards">
        <div v-for="(r, i) in shown" :key="rowId(r) || i" class="card">
          <div class="c-head">
            <span class="c-title lm-ellipsis">{{ columns.length ? formatCell(columns[0].kind, r[columns[0].key]) : '' }}</span>
            <Menu v-if="actions.length" :items="menu(r)" align="end"><IconBtn icon="more" :size="16" :label="$t('common.more')" /></Menu>
          </div>
          <div v-for="c in columns.slice(1)" :key="c.key" class="c-row"><span class="lm-faint">{{ title(c) }}</span><span class="c-val" :class="{ 'lm-mono': c.kind === 'text' }">{{ formatCell(c.kind, r[c.key]) }}</span></div>
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.gt { min-width: 0; }
.bar { display: flex; align-items: center; gap: 10px; margin-bottom: 10px; flex-wrap: wrap; }
.search { display: flex; align-items: center; gap: 6px; height: 30px; padding: 0 8px; border: 1px solid var(--border-strong); border-radius: var(--radius-m); color: var(--text-3); flex: 0 1 280px; min-width: 0; }
.search:focus-within { border-color: var(--accent); box-shadow: 0 0 0 2px var(--accent-soft); }
.search input { flex: 1; min-width: 0; border: 0; outline: none; background: transparent; font-size: 13px; color: var(--text); }
.iv { display: inline-flex; align-items: center; gap: 4px; color: var(--text-3); }
.iv-sel { height: 28px; border: 1px solid var(--border-strong); border-radius: var(--radius-m); background: var(--bg); padding: 0 4px; font-size: 12.5px; color: var(--text); }
.upd { font-size: 12px; font-variant-numeric: tabular-nums; }
.err { margin: 0 0 10px; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; }
.count { font-size: 12px; margin-bottom: 6px; }
.scroll-x { overflow-x: auto; border: 1px solid var(--border); border-radius: var(--radius-l); }
.lm-table td { white-space: nowrap; max-width: 420px; overflow: hidden; text-overflow: ellipsis; }
.lm-table td.wrap { white-space: pre-wrap; word-break: break-all; max-width: 520px; }
.r { text-align: right !important; }
.num { font-variant-numeric: tabular-nums; }
.w-act { width: 44px; text-align: right; }
.cards { display: flex; flex-direction: column; gap: 8px; }
.card { border: 1px solid var(--border); border-radius: var(--radius-l); padding: 8px 10px; min-width: 0; }
.c-head { display: flex; align-items: center; gap: 8px; min-width: 0; }
.c-title { flex: 1; min-width: 0; font-weight: 500; font-size: 13px; }
.c-row { display: flex; gap: 8px; font-size: 12.5px; padding: 2px 0; min-width: 0; }
.c-row .lm-faint { flex: none; min-width: 72px; }
.c-val { min-width: 0; word-break: break-all; white-space: pre-wrap; }
</style>
