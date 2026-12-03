<script setup lang="ts">
// 非关系库对象的结构（只读）：字段（抽样推断的类型分布）、索引、校验规则、映射、设置；统计放在标题栏下方。
// 驱动登记了自己的结构页（src/drivers/<驱动>，registerDriverUI 的 structure）时改用它。
import { computed, onMounted, ref, watch } from 'vue'
import type { Tab } from '@/modules/registry'
import Icon from '@/components/icons/Icon.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Segmented from '@/components/ui/Segmented.vue'
import InfoTip from '@/components/ui/InfoTip.vue'
import JsonView from '@/components/json/JsonView.vue'
import { fetchCollection, formatBytes, type CollectionIndex, type CollectionInfo } from '@/lib/meta'
import { useConns, openers } from '@/stores/conns'
import { useTabs } from '@/stores/tabs'
import { displayText } from '@/modules/grid/model'
import { driverStructure } from '@/drivers'
import { errorText, i18n, isZh } from '@/i18n'

const props = defineProps<{ tab: Tab; active: boolean }>()
const conns = useConns()
const tabs = useTabs()
const t = i18n.global.t

const conn = computed(() => conns.byId[props.tab.params.connectionId])
/** 驱动自己的结构页 */
const custom = computed(() => driverStructure(conn.value?.driver))
const db = computed<string>(() => props.tab.params.database || '')
const name = computed<string>(() => props.tab.params.name || '')
const catalog = computed<string>(() => props.tab.params.catalog || '')
const info = ref<CollectionInfo | null>(null)
const loading = ref(false)
const error = ref('')
const section = ref<string>(props.tab.params.section || 'fields')

async function load() {
  if (!conn.value || custom.value) return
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
watch(section, (s) => tabs.setParams(props.tab.id, { section: s }))

const sections = computed(() => {
  const i = info.value
  const out = [{ value: 'fields', label: t('structure.fields') }, { value: 'indexes', label: t('structure.indexes') }]
  if (i?.validator) out.push({ value: 'validator', label: t('structure.validator') })
  if (i?.mapping) out.push({ value: 'mapping', label: t('structure.mapping') })
  if (i?.settings) out.push({ value: 'settings', label: t('structure.settings') })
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

function types(m: Record<string, number>) {
  return Object.entries(m || {}).sort((a, b) => b[1] - a[1])
}

function keysText(ix: CollectionIndex) {
  return Object.entries(ix.keys || {}).map(([k, v]) => `${k}: ${typeof v === 'string' ? v : JSON.stringify(v)}`).join(', ')
}
</script>

<template>
  <component :is="custom" v-if="custom" :tab="tab" :active="active" />
  <div v-else class="st">
    <div class="lm-toolbar">
      <Icon name="columns" :size="16" class="ticon" />
      <span class="title lm-ellipsis">{{ name }}</span>
      <span v-if="info?.kind" class="lm-badge">{{ info.kind }}</span>
      <span class="lm-faint where lm-ellipsis">{{ [catalog, db].filter(Boolean).join(' · ') }}</span>
      <span class="lm-spacer" />
      <IconBtn icon="table" :size="16" :label="$t('explorer.openData')" @click="conn && openers.table(tabs, conn, db, name, catalog ? { catalog } : {})" />
      <IconBtn icon="terminal" :size="16" :label="$t('explorer.newConsole')" @click="conn && openers.console(tabs, conn, db, { catalog })" />
      <IconBtn icon="refresh" :size="16" :label="$t('common.refresh')" :disabled="loading" @click="load" />
    </div>
    <div v-if="info" class="subbar">
      <div class="seg-wrap"><Segmented v-model="section" :options="sections" /></div>
      <span class="lm-spacer" />
      <span v-for="[k, v] in stats" :key="k" class="stat"><span class="lm-faint">{{ k }}</span> {{ v }}</span>
      <span v-for="a in info.aliases || []" :key="a" class="lm-badge accent">{{ a }}</span>
    </div>
    <div class="body">
      <div v-if="error" class="err"><Icon name="error" :size="16" /><span>{{ error }}</span></div>
      <div v-else-if="!info" class="lm-empty">{{ $t('common.loading') }}</div>
      <template v-else>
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
                  <td class="lm-mono fname" :class="{ key: info.key?.includes(f.name) }"><Icon v-if="info.key?.includes(f.name)" name="key" :size="11" class="pk" />{{ f.name }}</td>
                  <td><span v-for="[ty, share] in types(f.types)" :key="ty" class="ty">{{ ty }}<span v-if="Object.keys(f.types).length > 1" class="lm-faint"> {{ pct(share) }}</span></span></td>
                  <td class="r num">{{ info.sampled ? pct(f.count / info.sampled) : fmtInt(f.count) }}</td>
                  <td class="lm-mono sample lm-ellipsis" :title="f.sample !== undefined ? displayText(f.sample) : ''">{{ f.sample !== undefined ? displayText(f.sample) : '' }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
        <div v-else-if="section === 'indexes'" class="pane">
          <div v-if="!info.indexes.length" class="lm-empty">{{ $t('structure.noIndexes') }}</div>
          <div v-else class="scroll-x">
            <table class="lm-table">
              <thead><tr><th>{{ $t('structure.indexName') }}</th><th>{{ $t('structure.keys') }}</th><th>{{ $t('structure.props') }}</th></tr></thead>
              <tbody>
                <tr v-for="ix in info.indexes" :key="ix.name">
                  <td class="lm-mono">{{ ix.name }}</td>
                  <td class="lm-mono">{{ keysText(ix) }}</td>
                  <td class="props">
                    <span v-if="ix.unique" class="lm-badge accent">UNIQUE</span>
                    <span v-if="ix.sparse" class="lm-badge">SPARSE</span>
                    <span v-if="ix.ttl !== null && ix.ttl !== undefined" class="lm-badge">TTL {{ ix.ttl }}s</span>
                    <span v-if="ix.partial" class="lm-badge" :title="JSON.stringify(ix.partial)">PARTIAL</span>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
        <div v-else class="pane json">
          <JsonView :value="section === 'validator' ? info.validator : section === 'mapping' ? info.mapping : info.settings" :expand-depth="2" />
        </div>
      </template>
    </div>
  </div>
</template>

<style scoped>
.st { display: flex; flex-direction: column; flex: 1; min-height: 0; height: 100%; min-width: 0; }
.ticon { color: var(--text-2); margin: 0 2px 0 4px; }
.title { font-weight: 500; font-size: 13px; min-width: 0; }
.where { font-size: 12px; min-width: 0; }
.subbar { flex: none; display: flex; align-items: center; gap: 12px; padding: 6px 12px; border-bottom: 1px solid var(--border); min-width: 0; flex-wrap: wrap; }
.seg-wrap { min-width: 0; overflow-x: auto; scrollbar-width: none; }
.seg-wrap::-webkit-scrollbar { display: none; }
.stat { font-size: 12px; white-space: nowrap; font-variant-numeric: tabular-nums; }
.body { flex: 1; min-height: 0; overflow: auto; position: relative; }
.pane { padding: 12px 16px 40px; min-width: 0; }
.pane.json { padding: 0; height: 100%; }
.cap { display: flex; align-items: center; gap: 4px; font-size: 12.5px; color: var(--text-2); margin-bottom: 8px; }
.scroll-x { overflow-x: auto; border: 1px solid var(--border); border-radius: var(--radius-l); }
.fname { white-space: nowrap; }
.fname.key { font-weight: 600; }
.pk { color: var(--c-yellow); display: inline-block; margin-right: 4px; vertical-align: -1px; }
.ty { display: inline-flex; align-items: center; margin-right: 10px; font-size: 12.5px; white-space: nowrap; font-family: var(--font-mono); }
.r { text-align: right !important; }
.num { font-variant-numeric: tabular-nums; white-space: nowrap; }
.sample { max-width: 320px; color: var(--text-2); }
.props { display: flex; gap: 6px; flex-wrap: wrap; }
.err { margin: 16px; padding: 12px 14px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); display: flex; gap: 8px; align-items: flex-start; font-size: 13px; white-space: pre-wrap; }
@media (max-width: 760px) { .pane { padding: 10px 10px 40px; } .subbar { padding: 6px 10px; } }
</style>
