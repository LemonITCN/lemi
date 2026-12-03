<script setup lang="ts">
// 表格标签：驱动登记了专用视图（registerDriverUI 的 dataView，例如 Redis 的键视图）时用它，否则用通用表格页。
// 刷新后恢复的标签要等连接列表取回来才知道是哪个驱动，期间先不渲染。
import { computed, onMounted } from 'vue'
import TableView from './TableView.vue'
import type { Tab } from '@/modules/registry'
import { useConns } from '@/stores/conns'
import { driverDataView } from '@/drivers'

const props = defineProps<{ tab: Tab; active: boolean }>()
const conns = useConns()

const conn = computed(() => conns.byId[props.tab.params.connectionId])
const ready = computed(() => !!conn.value || (conns.list.length > 0 && !conns.loading))
const view = computed(() => (conn.value && driverDataView(conn.value.driver)) || TableView)

onMounted(() => { if (!conns.list.length && !conns.loading) conns.load() })
</script>

<template>
  <component :is="view" v-if="ready" :tab="tab" :active="active" />
</template>
