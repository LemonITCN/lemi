<script setup lang="ts">
// 通用监控的键值分区（设置、全部状态值）：可搜索的键值表，手动刷新。
import { onMounted, ref, shallowRef } from 'vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import KvTable from './KvTable.vue'
import { errorText } from '@/i18n'
import { formatClock } from './format'
import { fetchSection, type MonitorSection } from './generic'

const props = defineProps<{ connId: string; section: MonitorSection }>()
const data = shallowRef<Record<string, string> | null>(null)
const at = ref(0)
const error = ref('')
const loading = ref(false)

async function load() {
  loading.value = true
  try {
    const r = await fetchSection(props.connId, props.section.id)
    data.value = r.data?.values || {}
    at.value = r.at
    error.value = ''
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <div>
    <p v-if="error" class="err" role="alert">{{ error }}</p>
    <div v-if="!data && !error" class="lm-empty">{{ $t('common.loading') }}</div>
    <KvTable v-else-if="data" :data="data">
      <template #tools>
        <span v-if="at" class="lm-faint upd">{{ formatClock(at) }}</span>
        <IconBtn icon="refresh" :size="16" :label="$t('common.refresh')" :disabled="loading" @click="load" />
      </template>
    </KvTable>
  </div>
</template>

<style scoped>
.upd { font-size: 12px; font-variant-numeric: tabular-nums; }
.err { margin: 0 0 10px; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; }
</style>
