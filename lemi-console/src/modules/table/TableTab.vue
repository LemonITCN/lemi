<script setup lang="ts">
// 表格标签：驱动按数据模型登记了专用视图（例如 Redis 键视图，src/drivers/<id>/）时用它，否则用通用表格页。
// 刷新后恢复的标签要等连接列表（含驱动描述）取回来才知道数据模型，期间先不渲染。
import { computed, onMounted } from 'vue'
import TableView from './TableView.vue'
import type { Tab } from '@/modules/registry'
import { useConns } from '@/stores/conns'
import { modelOf } from '@/lib/dialect'
import { dataViewFor, lazyComponent } from '@/drivers'

const props = defineProps<{ tab: Tab; active: boolean }>()
const conns = useConns()

const conn = computed(() => conns.byId[props.tab.params.connectionId])
const ready = computed(() => !!conn.value || (conns.list.length > 0 && !conns.loading))
const view = computed(() => {
  const loader = conn.value ? dataViewFor(modelOf(conn.value)) : undefined
  return loader ? lazyComponent(loader) : TableView
})

onMounted(() => { if (!conns.list.length && !conns.loading) conns.load() })
</script>

<template>
  <component :is="view" v-if="ready" :tab="tab" :active="active" />
</template>
