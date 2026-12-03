<script setup lang="ts">
// 通用监控页（非 MySQL / SQLite 的驱动）：按 GET /monitor 返回的分区元数据渲染——表格（进程、大小排行、慢查询，可对行执行动作）、
// 键值（设置、全部状态值）、指标曲线（按 refresh_sec 取样，计数器换算成每秒速率）。分区说明放在「i」气泡里。
// 驱动登记了专用面板的分区（src/drivers/registry.ts 的 registerMonitorPanel，例如 Redis 的大键分析）用它代替通用渲染。
import { computed, ref, watch } from 'vue'
import type { Tab } from '@/modules/registry'
import Segmented from '@/components/ui/Segmented.vue'
import InfoTip from '@/components/ui/InfoTip.vue'
import GenericTablePane from './GenericTablePane.vue'
import GenericKvPane from './GenericKvPane.vue'
import GenericMetricsPane from './GenericMetricsPane.vue'
import { useTabs } from '@/stores/tabs'
import { useConns } from '@/stores/conns'
import { isZh } from '@/i18n'
import { lazyComponent, monitorPanelFor } from '@/drivers'
import { loc, type MonitorSection } from './generic'

const props = defineProps<{ tab: Tab; connId: string; connName: string; sections: MonitorSection[]; active: boolean; canManage: boolean; prod: boolean; mobile: boolean }>()
const tabs = useTabs()

const options = computed(() => props.sections.map((s) => ({ value: s.id, label: loc(s) })))
const initial = String(props.tab.params.gsection || props.tab.params.section || '')
const current = ref<string>(props.sections.some((s) => s.id === initial) ? initial : props.sections[0]?.id || '')
watch(() => props.sections, (list) => { if (!list.some((s) => s.id === current.value)) current.value = list[0]?.id || '' })
watch(current, (s) => tabs.setParams(props.tab.id, { gsection: s }))

const sec = computed(() => props.sections.find((s) => s.id === current.value))
// 驱动登记的专用面板（src/drivers/<id>/，例如 Redis 的大键分析与慢日志）
const conns = useConns()
const panel = computed(() => {
  const loader = sec.value ? monitorPanelFor(conns.byId[props.connId]?.driver, sec.value.id) : undefined
  return loader ? lazyComponent(loader) : null
})
const help = computed(() => (sec.value ? (!isZh() && sec.value.help_en) || sec.value.help || '' : ''))
</script>

<template>
  <div class="gm">
    <div class="subbar">
      <div class="seg-wrap"><Segmented v-model="current" :options="options" /></div>
      <InfoTip v-if="help" :text="help" :width="320" />
    </div>
    <div class="body">
      <div v-if="!sections.length" class="lm-empty">{{ $t('monitor.noSections') }}</div>
      <div v-else-if="sec" class="content">
        <component :is="panel" v-if="panel" :key="'p:' + sec.id" :tab="tab" :conn-id="connId" :conn-name="connName" :section="sec" :active="active"
          :can-manage="canManage" :prod="prod" :mobile="mobile" />
        <GenericTablePane v-else-if="sec.kind === 'table'" :key="sec.id" :tab="tab" :conn-id="connId" :conn-name="connName" :section="sec" :active="active"
          :can-manage="canManage" :prod="prod" :mobile="mobile" />
        <GenericMetricsPane v-else-if="sec.kind === 'metrics'" :key="sec.id" :conn-id="connId" :section="sec" :active="active" />
        <GenericKvPane v-else :key="sec.id" :conn-id="connId" :section="sec" />
      </div>
    </div>
  </div>
</template>

<style scoped>
.gm { display: flex; flex-direction: column; flex: 1; min-height: 0; min-width: 0; }
.subbar { flex: none; display: flex; align-items: center; gap: 8px; padding: 6px 12px; border-bottom: 1px solid var(--border); min-width: 0; }
.seg-wrap { min-width: 0; overflow-x: auto; scrollbar-width: none; }
.seg-wrap::-webkit-scrollbar { display: none; }
.body { flex: 1; min-height: 0; overflow: auto; position: relative; }
.content { padding: 12px 16px 40px; min-width: 0; }
@media (max-width: 760px) { .content { padding: 10px 10px 40px; } .subbar { padding: 6px 10px; } }
</style>
