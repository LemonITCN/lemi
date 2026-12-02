<script setup lang="ts">
// PostgreSQL 服务器状态：每 5 秒取一次 /monitor/status（pg_stat_database 汇总 + 连接数），按相邻两次差值算每秒事务、
// 缓存命中率、读写行数，保留最近 60 个点画曲线。指标名见 docs/drivers/postgres.md §11。
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import Btn from '@/components/ui/Btn.vue'
import MetricChart, { type MetricSeries } from '@/modules/monitor/MetricChart.vue'
import KvTable from '@/modules/monitor/KvTable.vue'
import { errorText, i18n } from '@/i18n'
import { formatBytes } from '@/lib/meta'
import { fetchMonitor, formatClock, formatCompact, formatInt, formatUptime, num } from '@/modules/monitor/format'

const props = defineProps<{ connId: string; active: boolean }>()
const t = i18n.global.t
const INTERVAL = 5000
const KEEP = 60

interface Sample { at: number; tps: number | null; hit: number | null; read: number | null; write: number | null; conn: number | null; active: number | null }

const samples = shallowRef<Sample[]>([])
const latest = shallowRef<Record<string, string> | null>(null)
const updatedAt = ref(0)
const error = ref('')
const loading = ref(false)
const showAll = ref(false)
let prev: { at: number; s: Record<string, string> } | null = null
let timer: ReturnType<typeof setTimeout> | undefined
let alive = true

function ingest(at: number, s: Record<string, string>) {
  const next: Sample = { at, tps: null, hit: null, read: null, write: null, conn: num(s.connections), active: num(s.active) }
  const list = samples.value.slice()
  // 服务器重启（uptime 变小）或统计被重置时计数器归零，丢弃上一次的基准
  if (prev && at > prev.at && num(s.uptime) >= num(prev.s.uptime) && num(s.xact_commit) >= num(prev.s.xact_commit)) {
    const p = prev.s
    const dt = (at - prev.at) / 1000
    const d = (k: string) => Math.max(0, num(s[k]) - num(p[k]))
    next.tps = (d('xact_commit') + d('xact_rollback')) / dt
    const hit = d('blks_hit')
    const rd = d('blks_read')
    next.hit = hit + rd > 0 ? (hit / (hit + rd)) * 100 : (list.length ? list[list.length - 1].hit : null)
    next.read = (d('tup_returned') + d('tup_fetched')) / dt
    next.write = (d('tup_inserted') + d('tup_updated') + d('tup_deleted')) / dt
    if (dt * 1000 > INTERVAL * 3) list.push({ at: prev.at + 1, tps: null, hit: null, read: null, write: null, conn: null, active: null })
  }
  if (next.hit === null) {
    const hit = num(s.blks_hit)
    const rd = num(s.blks_read)
    if (hit + rd > 0) next.hit = (hit / (hit + rd)) * 100
  }
  list.push(next)
  samples.value = list.slice(-KEEP)
  prev = { at, s }
}

async function poll() {
  clearTimeout(timer)
  if (!alive || loading.value) return
  loading.value = true
  try {
    const r = await fetchMonitor<Record<string, string>>(props.connId, 'status')
    if (!alive) return
    latest.value = r.data || {}
    updatedAt.value = r.at
    error.value = ''
    ingest(r.at, r.data || {})
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
  clearTimeout(timer)
  if (alive && props.active) timer = setTimeout(poll, INTERVAL)
}

watch(() => props.active, (a) => { if (a) poll(); else clearTimeout(timer) }, { immediate: true })
onBeforeUnmount(() => { alive = false; clearTimeout(timer) })

function series(key: keyof Sample, name: string, slot: 1 | 2 = 1): MetricSeries {
  return { name, slot, data: samples.value.map((x) => [x.at, x[key] as number | null]) }
}
function lastOf(key: keyof Sample): number | null {
  for (let i = samples.value.length - 1; i >= 0; i--) {
    const v = samples.value[i][key]
    if (v !== null && v !== undefined) return v as number
  }
  return null
}
const fmtRate = (v: number) => formatCompact(v)
const fmtPct = (v: number) => v.toFixed(v >= 99.95 || v < 10 ? 1 : 2) + '%'
const show = (v: number | null, f: (n: number) => string) => (v === null ? '—' : f(v))

const cards = computed(() => [
  { key: 'tps', title: t('postgres.monitor.tps'), series: [series('tps', 'TPS')], values: [{ name: 'TPS', slot: 1 as const, value: show(lastOf('tps'), fmtRate) }], format: fmtRate, min: 0 },
  { key: 'hit', title: t('postgres.monitor.hit'), series: [series('hit', t('postgres.monitor.hit'))], values: [{ name: '', slot: 1 as const, value: show(lastOf('hit'), fmtPct) }], format: fmtPct, max: 100 },
  {
    key: 'rows', title: t('postgres.monitor.rowsRead') + ' / ' + t('postgres.monitor.rowsWritten'),
    series: [series('read', t('postgres.monitor.rowsRead'), 1), series('write', t('postgres.monitor.rowsWritten'), 2)],
    values: [{ name: t('postgres.monitor.rowsRead'), slot: 1 as const, value: show(lastOf('read'), fmtRate) }, { name: t('postgres.monitor.rowsWritten'), slot: 2 as const, value: show(lastOf('write'), fmtRate) }],
    format: fmtRate, min: 0,
  },
  {
    key: 'conn', title: t('postgres.monitor.conns'), series: [series('conn', t('postgres.monitor.conns'), 1), series('active', t('postgres.monitor.active'), 2)],
    values: [{ name: t('postgres.monitor.conns'), slot: 1 as const, value: show(lastOf('conn'), (v) => formatInt(v)) }, { name: t('postgres.monitor.active'), slot: 2 as const, value: show(lastOf('active'), (v) => formatInt(v)) }],
    format: (v: number) => formatInt(v), min: 0,
  },
])

const keyRows = computed<[string, string][]>(() => {
  const s = latest.value
  if (!s) return []
  return [
    [t('postgres.monitor.uptime'), s.uptime ? formatUptime(s.uptime) : '—'],
    [t('postgres.monitor.conns'), `${formatInt(s.connections)} / ${formatInt(s.max_connections)}`],
    [t('postgres.monitor.active'), formatInt(s.active)],
    [t('postgres.monitor.idleTx'), formatInt(s.idle_in_transaction)],
    [t('postgres.monitor.waiting'), formatInt(s.waiting)],
    [t('postgres.monitor.deadlocks'), formatInt(s.deadlocks)],
    [t('postgres.monitor.tempBytes'), formatBytes(num(s.temp_bytes))],
    [t('postgres.monitor.dbSize'), formatBytes(num(s.db_size))],
    [s.in_recovery === 't' ? t('postgres.monitor.recovery') : t('postgres.monitor.primary'), s.wal_bytes ? t('postgres.monitor.wal') + ' ' + formatBytes(num(s.wal_bytes)) : '—'],
  ]
})
</script>

<template>
  <div class="status lm-monitor">
    <div class="bar">
      <span class="lm-faint hint">{{ $t('postgres.monitor.statusHint') }}</span>
      <span class="lm-spacer" />
      <span v-if="updatedAt" class="lm-faint upd" :class="{ busy: loading }">{{ $t('monitor.updated', { time: formatClock(updatedAt) }) }}</span>
    </div>
    <p v-if="error" class="err" role="alert">{{ error }}</p>
    <div v-if="!samples.length && !error" class="lm-empty">{{ $t('common.loading') }}</div>
    <template v-if="samples.length">
      <div class="cards">
        <section v-for="c in cards" :key="c.key" class="card">
          <header class="card-head">
            <span class="card-title">{{ c.title }}</span>
            <div v-if="c.values.length === 1" class="big">{{ c.values[0].value }}</div>
            <div v-else class="legend">
              <span v-for="v in c.values" :key="v.name" class="lg"><i class="key" :class="'s' + v.slot" /><b>{{ v.value }}</b><span class="lg-name">{{ v.name }}</span></span>
            </div>
          </header>
          <MetricChart :series="c.series" :format="c.format" :min="c.min" :max="c.max" />
        </section>
      </div>
      <h3 class="h">{{ $t('monitor.keyStatus') }}</h3>
      <div class="keys">
        <div v-for="[k, v] in keyRows" :key="k" class="key-row"><span class="k">{{ k }}</span><span class="v">{{ v }}</span></div>
      </div>
      <div class="all">
        <Btn size="sm" variant="ghost" :icon="showAll ? 'chevron-down' : 'chevron-right'" @click="showAll = !showAll">{{ $t('monitor.allStatus') }}</Btn>
        <KvTable v-if="showAll" :data="latest" :placeholder="$t('monitor.searchStatus')" />
      </div>
    </template>
  </div>
</template>

<style scoped>
.status { min-width: 0; }
.bar { display: flex; align-items: center; gap: 8px; margin-bottom: 12px; flex-wrap: wrap; }
.hint, .upd { font-size: 12px; }
.upd.busy { opacity: .6; }
.err { margin: 0 0 12px; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; }
.cards { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 12px; }
.card { border: 1px solid var(--border); border-radius: var(--radius-l); padding: 12px 12px 8px; background: var(--viz-surface); min-width: 0; }
.card-head { display: flex; flex-direction: column; gap: 2px; margin-bottom: 6px; min-width: 0; }
.card-title { font-size: 12.5px; color: var(--text-2); display: inline-flex; align-items: center; gap: 4px; }
.big { font-size: 22px; font-weight: 600; color: var(--text); line-height: 1.3; }
.legend { display: flex; flex-wrap: wrap; gap: 4px 16px; min-height: 29px; align-items: center; }
.lg { display: inline-flex; align-items: center; gap: 6px; font-size: 12.5px; }
.lg b { font-size: 16px; font-weight: 600; color: var(--text); }
.lg-name { color: var(--text-2); }
.key { width: 12px; height: 2px; border-radius: 1px; display: inline-block; }
.key.s1 { background: var(--viz-1); }
.key.s2 { background: var(--viz-2); }
.h { font-size: 13px; font-weight: 600; margin: 20px 0 8px; }
.keys { display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); border: 1px solid var(--border); border-radius: var(--radius-l); overflow: hidden; }
.key-row { display: flex; justify-content: space-between; gap: 12px; padding: 6px 12px; border-bottom: 1px solid var(--border); font-size: 13px; min-width: 0; }
.key-row .k { color: var(--text-2); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
.key-row .v { font-variant-numeric: tabular-nums; white-space: nowrap; }
.all { margin-top: 16px; display: flex; flex-direction: column; gap: 8px; align-items: flex-start; }
.all > :deep(.kv) { align-self: stretch; }
@media (max-width: 760px) { .cards { grid-template-columns: 1fr; } }
</style>
