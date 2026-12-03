<script setup lang="ts">
// 大键分析（监控页的 bigkeys 分区，docs/drivers/redis.md §11.1）：服务端后台 SCAN + MEMORY USAGE，可取消；
// 这里选范围与参数、开始 / 取消、运行中定时取进度，结果按内存降序，可点开键视图；按类型汇总。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { Tab } from '@/modules/registry'
import Btn from '@/components/ui/Btn.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Icon from '@/components/icons/Icon.vue'
import InfoTip from '@/components/ui/InfoTip.vue'
import { api } from '@/api/client'
import { formatBytes } from '@/lib/meta'
import { ROOT_LEVEL } from '@/lib/nav'
import { useConns, openers } from '@/stores/conns'
import { useTabs } from '@/stores/tabs'
import { errorText, i18n } from '@/i18n'
import { formatCell, type MonitorData, type MonitorSection } from '@/modules/monitor/generic'
import { formatInt } from '@/modules/monitor/format'

const props = defineProps<{ tab: Tab; connId: string; connName: string; section: MonitorSection; active: boolean; canManage: boolean; prod: boolean; mobile: boolean }>()
const conns = useConns()
const tabs = useTabs()
const t = i18n.global.t

const dbs = ref<string[]>([])
const db = ref<string>(props.tab.params.bkDb || '0')
const type = ref<string>(props.tab.params.bkType || '')
const pattern = ref<string>(props.tab.params.bkPattern || '')
const top = ref<number>(props.tab.params.bkTop || 100)
const samples = ref<number>(props.tab.params.bkSamples || 5)
const data = ref<MonitorData | null>(null)
const error = ref('')
const busy = ref(false)
let timer: ReturnType<typeof setTimeout> | undefined
let alive = true

const v = computed(() => data.value?.values || {})
const state = computed(() => v.value.state || 'idle')
const running = computed(() => state.value === 'running')
const scanned = computed(() => Number(v.value.scanned || 0))
const total = computed(() => Number(v.value.total || 0))
const pct = computed(() => (total.value > 0 ? Math.min(100, Math.round((scanned.value / total.value) * 100)) : 0))
const rows = computed(() => data.value?.rows || [])
const hasNode = computed(() => rows.value.some((r) => r.node))
const byType = computed(() => {
  try {
    const raw = v.value.by_type ? JSON.parse(v.value.by_type) : null
    if (!raw || typeof raw !== 'object') return []
    // 兼容两种写法：{类型: {count, bytes}} 或 [{type, count, bytes}]
    const list = Array.isArray(raw) ? raw : Object.entries(raw).map(([k, x]: [string, any]) => ({ type: k, ...(x || {}) }))
    return list.map((x: any) => ({ type: String(x.type), count: Number(x.count || 0), bytes: Number(x.bytes || 0) })).sort((a, b) => b.bytes - a.bytes || b.count - a.count)
  } catch { return [] }
})

watch([db, type, pattern, top, samples], () => tabs.setParams(props.tab.id, { bkDb: db.value, bkType: type.value, bkPattern: pattern.value, bkTop: top.value, bkSamples: samples.value }))

async function call(op: '' | 'start' | 'cancel') {
  clearTimeout(timer)
  const q = new URLSearchParams()
  if (op) q.set('op', op)
  if (op === 'start') {
    q.set('db', db.value)
    q.set('limit', String(top.value))
    q.set('samples', String(samples.value))
    if (type.value) q.set('type', type.value)
    if (pattern.value.trim()) q.set('pattern', pattern.value.trim())
  }
  busy.value = !!op
  try {
    const r = await api.get(`/connections/${props.connId}/monitor/bigkeys${q.toString() ? '?' + q : ''}`)
    if (!alive) return
    data.value = r.data || null
    error.value = ''
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
  schedule()
}

/** 扫描进行中且标签在前台时每 1.5 秒取一次进度 */
function schedule() {
  clearTimeout(timer)
  if (alive && props.active && running.value) timer = setTimeout(() => call(''), 1500)
}

watch(() => props.active, (a) => { if (a) call(''); else clearTimeout(timer) })
onMounted(async () => {
  call('')
  try {
    const lv = await conns.loadNav(props.connId, ROOT_LEVEL)
    dbs.value = lv.nodes.filter((n) => n.kind === 'database').map((n) => n.ref?.db || n.name)
    if (dbs.value.length && !dbs.value.includes(db.value)) db.value = dbs.value[0]
  } catch { /* 取不到库清单时只能手填 */ }
})
onBeforeUnmount(() => { alive = false; clearTimeout(timer) })

function openKey(r: Record<string, any>) {
  const c = conns.byId[props.connId]
  if (c && r.key !== undefined) openers.table(tabs, c, String(r.db ?? db.value), String(r.key))
}

const TYPES = ['', 'string', 'hash', 'list', 'set', 'zset', 'stream', 'ReJSON-RL']
const stateLabel = computed(() => t('redis.bigkeys.state.' + state.value))
const when = (ms: unknown) => (ms ? formatCell('datetime', Number(ms)) : '')
</script>

<template>
  <div class="bk">
    <form class="opts" @submit.prevent="call('start')">
      <label class="o">
        <span class="lm-label">{{ $t('redis.bigkeys.db') }}</span>
        <select v-if="dbs.length" v-model="db" class="lm-select" :disabled="running"><option v-for="d in dbs" :key="d" :value="d">db{{ d }}</option></select>
        <input v-else v-model="db" class="lm-select lm-mono" :disabled="running" />
      </label>
      <label class="o">
        <span class="lm-label">{{ $t('redis.bigkeys.type') }}</span>
        <select v-model="type" class="lm-select" :disabled="running"><option v-for="x in TYPES" :key="x" :value="x">{{ x || $t('redis.bigkeys.allTypes') }}</option></select>
      </label>
      <label class="o grow">
        <span class="lm-label">{{ $t('redis.bigkeys.pattern') }}</span>
        <input v-model="pattern" class="lm-select lm-mono" :disabled="running" placeholder="*" spellcheck="false" />
      </label>
      <label class="o small">
        <span class="lm-label">{{ $t('redis.bigkeys.top') }}</span>
        <input v-model.number="top" type="number" min="1" max="1000" class="lm-select" :disabled="running" />
      </label>
      <label class="o small">
        <span class="lm-label">{{ $t('redis.bigkeys.samples') }}<InfoTip :width="260" :text="$t('redis.bigkeys.samplesHelp')" /></span>
        <input v-model.number="samples" type="number" min="0" max="1000" class="lm-select" :disabled="running" />
      </label>
      <div class="go">
        <Btn v-if="running" icon="stop" :loading="busy" @click="call('cancel')">{{ $t('redis.bigkeys.cancel') }}</Btn>
        <Btn v-else variant="primary" icon="play" :loading="busy" @click="call('start')">{{ state === 'idle' ? $t('redis.bigkeys.start') : $t('redis.bigkeys.rescan') }}</Btn>
      </div>
    </form>

    <p v-if="error" class="err" role="alert">{{ error }}</p>

    <div v-if="data" class="prog">
      <span class="st" :class="state">{{ stateLabel }}</span>
      <template v-if="state !== 'idle'">
        <div class="bar"><div class="fill" :style="{ width: (state === 'done' ? 100 : pct) + '%' }" /></div>
        <span class="lm-faint num">{{ $t('redis.bigkeys.scanned', { n: formatInt(scanned), total: total ? formatInt(total) : '—' }) }}</span>
        <span v-if="v.db" class="lm-faint">db{{ v.db }}</span>
        <span v-if="v.started_at" class="lm-faint">{{ when(v.started_at) }}</span>
      </template>
      <span class="lm-spacer" />
      <IconBtn icon="refresh" :size="15" :label="$t('common.refresh')" @click="call('')" />
    </div>
    <p v-if="v.error" class="err">{{ v.error }}</p>

    <div v-if="byType.length" class="types">
      <div class="th">{{ $t('redis.bigkeys.byType') }}</div>
      <div class="tgrid">
        <div v-for="x in byType" :key="x.type" class="tc">
          <span class="lm-badge">{{ x.type }}</span>
          <span class="num">{{ $t('redis.bigkeys.keysN', { n: formatInt(x.count) }) }}</span>
          <span class="num lm-faint">{{ x.bytes ? formatBytes(x.bytes) : '' }}</span>
        </div>
      </div>
    </div>

    <div v-if="rows.length" class="scroll-x">
      <table class="lm-table">
        <thead><tr>
          <th class="r w-n">#</th><th>{{ $t('redis.bigkeys.key') }}</th><th>{{ $t('redis.bigkeys.type') }}</th>
          <th class="r">{{ $t('redis.bigkeys.bytes') }}</th><th class="r">{{ $t('redis.bigkeys.length') }}</th><th class="r">TTL</th>
          <th v-if="hasNode">{{ $t('redis.bigkeys.node') }}</th>
        </tr></thead>
        <tbody>
          <tr v-for="(r, i) in rows" :key="String(r.node || '') + ':' + String(r.db ?? '') + ':' + String(r.key)">
            <td class="r num lm-faint">{{ i + 1 }}</td>
            <td class="key"><button type="button" class="link lm-mono" :title="String(r.key)" @click="openKey(r)">{{ r.key }}</button></td>
            <td><span class="lm-badge">{{ r.type }}</span></td>
            <td class="r num">{{ r.bytes !== undefined && r.bytes !== null && r.bytes !== '' ? formatBytes(Number(r.bytes)) : '—' }}</td>
            <td class="r num">{{ formatInt(r.length) }}</td>
            <td class="r num">{{ Number(r.ttl) < 0 ? '—' : formatInt(r.ttl) }}</td>
            <td v-if="hasNode" class="lm-mono lm-faint">{{ r.node }}</td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-else-if="data && state !== 'running' && state !== 'idle'" class="lm-empty">{{ $t('redis.bigkeys.empty') }}</div>
    <div v-else-if="data && state === 'idle'" class="lm-empty"><Icon name="chart" :size="22" :stroke="1.3" /></div>
  </div>
</template>

<style scoped>
.bk { min-width: 0; display: flex; flex-direction: column; gap: 12px; }
.opts { display: flex; flex-wrap: wrap; gap: 10px; align-items: flex-end; }
.o { display: flex; flex-direction: column; gap: 4px; width: 140px; }
.o.grow { flex: 1 1 180px; width: auto; }
.o.small { width: 96px; }
.o .lm-label { display: inline-flex; align-items: center; gap: 4px; }
.go { display: flex; gap: 8px; }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; }
.prog { display: flex; align-items: center; gap: 10px; font-size: 12.5px; flex-wrap: wrap; }
.st { font-weight: 600; }
.st.running { color: var(--accent); }
.st.error, .st.canceled { color: var(--warning); }
.bar { width: 200px; height: 6px; border-radius: 3px; background: var(--bg-active); overflow: hidden; }
.fill { height: 100%; background: var(--accent); transition: width .3s; }
.num { font-variant-numeric: tabular-nums; }
.types { border: 1px solid var(--border); border-radius: var(--radius-l); padding: 8px 10px; }
.th { font-size: 12px; color: var(--text-2); margin-bottom: 6px; }
.tgrid { display: grid; grid-template-columns: repeat(auto-fill, minmax(220px, 1fr)); gap: 6px 14px; }
.tc { display: flex; align-items: center; gap: 8px; font-size: 12.5px; }
.scroll-x { overflow-x: auto; border: 1px solid var(--border); border-radius: var(--radius-l); }
.r { text-align: right !important; }
.w-n { width: 44px; }
.key { max-width: 420px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.link { border: 0; background: none; padding: 0; color: var(--accent); font-size: 12.5px; max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-align: left; }
.link:hover { text-decoration: underline; }
@media (max-width: 760px) { .o, .o.small { width: calc(50% - 5px); } .bar { width: 120px; } }
</style>
