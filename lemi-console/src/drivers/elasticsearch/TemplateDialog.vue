<script setup lang="ts">
// 新建或编辑模板（docs/drivers/elasticsearch.md §8.1）：类型（索引模板 / 组件模板）、名称、定义 JSON →
// POST /designer {db: "_", table: ""（新建）或 "_index_template/<名>" 等, spec: {kind, name, template}} 先预览再执行。
import { computed, ref } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Btn from '@/components/ui/Btn.vue'
import TextField from '@/components/ui/TextField.vue'
import CodeEditor from './CodeEditor.vue'
import type { Conn } from '@/stores/conns'
import { i18n } from '@/i18n'
import { openPlan } from './ui'
import { parseObject } from './forms'

const props = defineProps<{ conn: Conn; kind?: string; name?: string; table?: string; template?: unknown; onDone: (v?: boolean) => void }>()
const t = i18n.global.t

const SKELETON: Record<string, unknown> = {
  index_template: { index_patterns: ['logs-*'], priority: 100, template: { settings: { 'index.number_of_shards': 1 }, mappings: { properties: {} }, aliases: {} } },
  component_template: { template: { settings: {}, mappings: { properties: {} } } },
}

const editing = computed(() => !!props.name)
const open = ref(true)
const kind = ref(props.kind || 'index_template')
const name = ref(props.name || '')
const body = ref(JSON.stringify(props.template ?? SKELETON[kind.value] ?? {}, null, 2))
const error = ref('')
const busy = ref(false)

function onKind() {
  if (!editing.value) body.value = JSON.stringify(SKELETON[kind.value] ?? {}, null, 2)
}

async function submit() {
  error.value = ''
  const n = name.value.trim()
  if (!n) { error.value = t('es.template.nameBad'); return }
  const tpl = parseObject(body.value)
  if (!tpl) { error.value = t('es.template.bodyBad'); return }
  busy.value = true
  try {
    const title = (editing.value ? t('es.template.editTitle') : t('es.template.newTitle')) + ' · ' + n
    const r = await openPlan({ conn: props.conn, title, path: '/designer', body: { db: '_', table: props.table || '', spec: { kind: kind.value, name: n, template: tpl } } })
    if (r) close(true)
  } finally {
    busy.value = false
  }
}

function close(ok = false) {
  open.value = false
  props.onDone(ok)
}
</script>

<template>
  <Modal :open="open" :title="editing ? $t('es.template.editTitle') : $t('es.template.newTitle')" :width="680" @update:open="(v: boolean) => !v && close(false)">
    <form class="form" @submit.prevent="submit">
      <div class="row">
        <label class="lm-field">
          <span class="lm-label">{{ $t('es.template.kind') }}</span>
          <select v-model="kind" class="lm-select" :disabled="editing" @change="onKind">
            <option value="index_template">{{ $t('es.template.index_template') }}</option>
            <option value="component_template">{{ $t('es.template.component_template') }}</option>
            <option v-if="editing && kind === 'legacy_template'" value="legacy_template">{{ $t('es.template.legacy_template') }}</option>
          </select>
        </label>
        <TextField v-model="name" :label="$t('es.template.name') + ' *'" mono :disabled="editing" autocomplete="off" />
      </div>
      <div class="lm-field">
        <span class="lm-label">{{ $t('es.template.body') }}</span>
        <CodeEditor v-model="body" height="calc(42vh / var(--app-zoom))" />
      </div>
      <p v-if="error" class="err" role="alert">{{ error }}</p>
    </form>
    <template #footer>
      <Btn @click="close(false)">{{ $t('common.cancel') }}</Btn>
      <Btn variant="primary" :loading="busy" @click="submit">{{ $t('es.template.save') }}</Btn>
    </template>
  </Modal>
</template>

<style scoped>
.form { display: flex; flex-direction: column; gap: 14px; }
.row { display: grid; grid-template-columns: 200px 1fr; gap: 12px; }
@media (max-width: 760px) { .row { grid-template-columns: 1fr; } }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; white-space: pre-wrap; }
</style>
