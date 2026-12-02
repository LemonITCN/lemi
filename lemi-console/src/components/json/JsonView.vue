<script setup lang="ts">
// JSON 查看器：树（可折叠）/ 文本（格式化）两种视图，可复制。控制台的命令结果、整篇文档、执行计划共用。
import { computed, ref } from 'vue'
import Segmented from '@/components/ui/Segmented.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import JsonTree from './JsonTree.vue'
import { copyText } from '@/lib/clipboard'
import { useToast } from '@/stores/toast'
import { i18n } from '@/i18n'

const props = withDefaults(defineProps<{ value: unknown; expandDepth?: number; initial?: 'tree' | 'text' }>(), { expandDepth: 1, initial: 'tree' })
const t = i18n.global.t
const toast = useToast()
const mode = ref<string>(props.initial)
const text = computed(() => {
  try { return JSON.stringify(props.value, null, 2) ?? 'null' } catch { return String(props.value) }
})

async function copy() { if (await copyText(text.value)) toast.success(t('common.copied')) }
</script>

<template>
  <div class="jv">
    <div class="jv-bar">
      <Segmented v-model="mode" :options="[{ value: 'tree', label: $t('json.tree') }, { value: 'text', label: $t('json.text') }]" />
      <slot name="tools" />
      <span class="lm-spacer" />
      <IconBtn icon="copy" :size="15" :label="$t('common.copy')" @click="copy" />
    </div>
    <div class="jv-body">
      <JsonTree v-if="mode === 'tree'" :value="value" :expand-depth="expandDepth" />
      <pre v-else class="jv-text">{{ text }}</pre>
    </div>
  </div>
</template>

<style scoped>
.jv { display: flex; flex-direction: column; min-height: 0; height: 100%; min-width: 0; }
.jv-bar { display: flex; align-items: center; gap: 8px; padding: 6px 8px 6px 12px; flex: none; border-bottom: 1px solid var(--border); }
.jv-body { flex: 1; min-height: 0; overflow: auto; }
.jv-text { margin: 0; padding: 8px 12px 16px; font-family: var(--font-mono); font-size: 12.5px; line-height: 1.55; white-space: pre; color: var(--text); }
</style>
