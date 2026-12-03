<script setup lang="ts">
// 慢日志（监控页的 slow 分区，docs/drivers/redis.md §11）：SLOWLOG GET 的记录，命令可以展开看全文；连接管理者可以清空整个慢日志。
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type { Tab } from '@/modules/registry'
import Btn from '@/components/ui/Btn.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Icon from '@/components/icons/Icon.vue'
import { confirmDialog } from '@/lib/confirm'
import { useToast } from '@/stores/toast'
import { errorText, i18n } from '@/i18n'
import { fetchSection, formatCell, runMonitorAction, type MonitorSection } from '@/modules/monitor/generic'
import { formatClock, formatMs } from '@/modules/monitor/format'

const props = defineProps<{ tab: Tab; connId: string; connName: string; section: MonitorSection; active: boolean; canManage: boolean; prod: boolean; mobile: boolean }>()
const toast = useToast()
const t = i18n.global.t

const rows = ref<Record<string, any>[]>([])
const updatedAt = ref(0)
const error = ref('')
const loading = ref(false)
const loaded = ref(false)
const filter = ref('')
const open = ref<Record<string, boolean>>({})
let alive = true

async function load() {
  if (loading.value) return
  loading.value = true
  try {
    const r = await fetchSection(props.connId, props.section.id)
    if (!alive) return
    rows.value = r.data?.rows || []
    updatedAt.value = r.at
    error.value = ''
    loaded.value = true
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}
watch(() => props.active, (a) => { if (a) load() }, { immediate: true })
onBeforeUnmount(() => { alive = false })

const canReset = computed(() => props.canManage && (props.section.actions || []).some((a) => a.id === 'reset'))
const hasNode = computed(() => rows.value.some((r) => r.node))
const shown = computed(() => {
  const q = filter.value.trim().toLowerCase()
  if (!q) return rows.value
  return rows.value.filter((r) => [r.command, r.client, r.client_name, r.node].some((x) => String(x ?? '').toLowerCase().includes(q)))
})
const rid = (r: Record<string, any>, i: number) => `${r.node ?? ''}/${r.id ?? i}`

async function reset() {
  const lines = [t('redis.slow.resetHint')]
  if (props.prod) lines.push(t('monitor.prodWarn', { name: props.connName }))
  if (!(await confirmDialog({ title: t('redis.slow.resetTitle'), message: lines.join('\n\n'), danger: true, okText: t('redis.slow.reset') }))) return
  try {
    await runMonitorAction(props.connId, props.section.id, 'reset', '*')
    toast.success(t('redis.slow.resetDone'))
    load()
  } catch (e) {
    toast.error(errorText(e))
  }
}
</script>

<template>
  <div class="sl">
    <div class="bar">
      <div class="search"><Icon name="search" :size="14" /><input v-model="filter" :placeholder="$t('common.search')" spellcheck="false" /></div>
      <span class="lm-spacer" />
      <span v-if="updatedAt" class="lm-faint upd">{{ formatClock(updatedAt) }}</span>
      <Btn v-if="canReset" size="sm" variant="ghost" icon="trash" :disabled="!rows.length" @click="reset">{{ $t('redis.slow.reset') }}</Btn>
      <IconBtn icon="refresh" :size="16" :label="$t('common.refresh')" :disabled="loading" @click="load" />
    </div>
    <p v-if="error" class="err" role="alert">{{ error }}</p>
    <div v-if="!loaded && !error" class="lm-empty">{{ $t('common.loading') }}</div>
    <div v-else-if="loaded && !shown.length" class="lm-empty">{{ rows.length ? $t('monitor.noMatch') : $t('redis.slow.empty') }}</div>
    <div v-else-if="shown.length" class="list">
      <div v-for="(r, i) in shown" :key="rid(r, i)" class="item" :class="{ open: open[rid(r, i)] }" @click="open[rid(r, i)] = !open[rid(r, i)]">
        <div class="meta">
          <span class="dur num">{{ formatMs(r.duration) }}</span>
          <span class="lm-faint">{{ formatCell('datetime', r.time) }}</span>
          <span v-if="r.client" class="lm-faint lm-mono">{{ r.client }}</span>
          <span v-if="r.client_name" class="lm-badge">{{ r.client_name }}</span>
          <span v-if="hasNode && r.node" class="lm-faint lm-mono">{{ r.node }}</span>
          <span class="lm-spacer" />
          <span class="lm-faint id">#{{ r.id }}</span>
        </div>
        <code class="cmd">{{ r.command }}</code>
      </div>
    </div>
  </div>
</template>

<style scoped>
.sl { min-width: 0; }
.bar { display: flex; align-items: center; gap: 10px; margin-bottom: 10px; flex-wrap: wrap; }
.search { display: flex; align-items: center; gap: 6px; height: 30px; padding: 0 8px; border: 1px solid var(--border-strong); border-radius: var(--radius-m); color: var(--text-3); flex: 0 1 280px; min-width: 0; }
.search:focus-within { border-color: var(--accent); box-shadow: 0 0 0 2px var(--accent-soft); }
.search input { flex: 1; min-width: 0; border: 0; outline: none; background: transparent; font-size: 13px; color: var(--text); }
.upd { font-size: 12px; font-variant-numeric: tabular-nums; }
.err { margin: 0 0 10px; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; }
.list { border: 1px solid var(--border); border-radius: var(--radius-l); overflow: hidden; }
.item { padding: 8px 12px; border-bottom: 1px solid var(--border); cursor: pointer; min-width: 0; }
.item:last-child { border-bottom: 0; }
.item:hover { background: var(--bg-hover); }
.meta { display: flex; align-items: center; gap: 10px; font-size: 12px; flex-wrap: wrap; }
.dur { font-weight: 600; color: var(--warning); min-width: 64px; }
.num { font-variant-numeric: tabular-nums; }
.id { font-size: 11.5px; }
.cmd { display: block; margin-top: 4px; font-family: var(--font-mono); font-size: 12px; color: var(--text); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.item.open .cmd { white-space: pre-wrap; word-break: break-all; }
</style>
