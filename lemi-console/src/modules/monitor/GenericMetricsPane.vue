<script setup lang="ts">
// 通用监控的指标分区：按 refresh_sec（默认 5 秒）取样，rate 指标按相邻两次的差值算每秒速率，保留最近 60 个点；
// 同一 chart 名的曲线画在一张图里（复用 MetricChart），标签不活动时暂停。下面可以展开全部原始值。
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import Btn from '@/components/ui/Btn.vue'
import MetricChart, { type MetricSeries } from './MetricChart.vue'
import KvTable from './KvTable.vue'
import { errorText } from '@/i18n'
import { formatClock } from './format'
import { fetchSection, formatMetric, groupCharts, loc, metricPoint, type MonitorSection, type Point, type RawSample } from './generic'

const props = defineProps<{ connId: string; section: MonitorSection; active: boolean }>()
const KEEP = 60
const interval = computed(() => Math.max(1, props.section.refresh_sec || 5) * 1000)
const defs = computed(() => props.section.metrics || [])

const points = shallowRef<Point[]>([])
const latest = shallowRef<Record<string, string> | null>(null)
const updatedAt = ref(0)
const error = ref('')
const loading = ref(false)
const showAll = ref(false)
let prev: RawSample | null = null
let timer: ReturnType<typeof setTimeout> | undefined
let alive = true

function ingest(s: RawSample) {
  const list = points.value.slice()
  // 暂停后再取数：中间插一个空点，曲线断开而不是连成斜线
  if (prev && s.at - prev.at > interval.value * 3) list.push({ at: prev.at + 1, values: Object.fromEntries(defs.value.map((d) => [d.key, null])) })
  list.push(metricPoint(prev, s, defs.value))
  points.value = list.slice(-KEEP)
  prev = s
}

async function poll() {
  clearTimeout(timer)
  if (!alive || loading.value) return
  loading.value = true
  try {
    const r = await fetchSection(props.connId, props.section.id)
    if (!alive) return
    const values = r.data?.values || {}
    latest.value = values
    updatedAt.value = r.at
    error.value = ''
    ingest({ at: r.at, values })
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
  clearTimeout(timer)
  if (alive && props.active) timer = setTimeout(poll, interval.value)
}

watch(() => props.active, (a) => { if (a) poll(); else clearTimeout(timer) }, { immediate: true })
onBeforeUnmount(() => { alive = false; clearTimeout(timer) })

function lastOf(key: string): number | null {
  for (let i = points.value.length - 1; i >= 0; i--) {
    const v = points.value[i].values[key]
    if (v !== null && v !== undefined) return v
  }
  return null
}

const cards = computed(() => groupCharts(defs.value).map((group) => {
  const series: MetricSeries[] = group.map((d, i) => ({ name: loc(d), slot: (i === 0 ? 1 : 2) as 1 | 2, data: points.value.map((p) => [p.at, p.values[d.key] ?? null] as [number, number | null]) }))
  const first = group[0]
  return {
    key: group.map((d) => d.key).join('+'),
    title: group.map((d) => loc(d)).join(' / '),
    series,
    values: group.map((d, i) => ({ name: loc(d), slot: (i === 0 ? 1 : 2) as 1 | 2, value: formatMetric(d, lastOf(d.key)) })),
    format: (v: number) => formatMetric(first, v),
    min: 0,
    max: first.unit === 'percent' ? 100 : undefined,
  }
}))
</script>

<template>
  <div class="gm-metrics">
    <div class="bar">
      <span class="lm-spacer" />
      <span v-if="updatedAt" class="lm-faint upd" :class="{ busy: loading }">{{ $t('monitor.updated', { time: formatClock(updatedAt) }) }} · {{ $t('monitor.everyN', { n: interval / 1000 }) }}</span>
    </div>
    <p v-if="error" class="err" role="alert">{{ error }}</p>
    <div v-if="!points.length && !error" class="lm-empty">{{ $t('common.loading') }}</div>
    <template v-if="points.length">
      <div v-if="cards.length" class="cards">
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
      <div class="all">
        <Btn size="sm" variant="ghost" :icon="showAll ? 'chevron-down' : 'chevron-right'" @click="showAll = !showAll">{{ $t('monitor.allValues') }}</Btn>
        <KvTable v-if="showAll" :data="latest" />
      </div>
    </template>
  </div>
</template>

<style scoped>
.gm-metrics { min-width: 0; }
.bar { display: flex; align-items: center; gap: 8px; margin-bottom: 12px; flex-wrap: wrap; }
.upd { font-size: 12px; transition: opacity .2s; }
.upd.busy { opacity: .6; }
.err { margin: 0 0 12px; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; }
.cards { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 12px; }
.card { border: 1px solid var(--border); border-radius: var(--radius-l); padding: 12px 12px 8px; background: var(--viz-surface); min-width: 0; }
.card-head { display: flex; flex-direction: column; gap: 2px; margin-bottom: 6px; min-width: 0; }
.card-title { font-size: 12.5px; color: var(--text-2); }
.big { font-size: 22px; font-weight: 600; color: var(--text); line-height: 1.3; }
.legend { display: flex; flex-wrap: wrap; gap: 4px 16px; min-height: 29px; align-items: center; }
.lg { display: inline-flex; align-items: center; gap: 6px; font-size: 12.5px; }
.lg b { font-size: 16px; font-weight: 600; color: var(--text); }
.lg-name { color: var(--text-2); }
.key { width: 12px; height: 2px; border-radius: 1px; display: inline-block; }
.key.s1 { background: var(--viz-1); }
.key.s2 { background: var(--viz-2); }
.all { margin-top: 16px; display: flex; flex-direction: column; gap: 8px; align-items: flex-start; }
.all > :deep(.kv) { align-self: stretch; }
@media (max-width: 760px) { .cards { grid-template-columns: 1fr; } }
</style>
