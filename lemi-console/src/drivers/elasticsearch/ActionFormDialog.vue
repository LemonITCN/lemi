<script setup lang="ts">
// 驱动动作（/actions 的 es_* 动作）的参数表单：填完返回 params（数字字段转数字、JSON 字段解析），取消返回 undefined。
import { reactive, ref } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Btn from '@/components/ui/Btn.vue'
import TextField from '@/components/ui/TextField.vue'
import CodeEditor from './CodeEditor.vue'
import { i18n } from '@/i18n'

export interface FormSpec {
  key: string
  label: string
  type: 'text' | 'number' | 'json' | 'select'
  required?: boolean
  value?: string
  placeholder?: string
  options?: { value: string; label: string }[]
}

const props = defineProps<{ title: string; fields: FormSpec[]; onDone: (v?: Record<string, unknown>) => void }>()
const t = i18n.global.t
const open = ref(true)
const values = reactive<Record<string, string>>(Object.fromEntries(props.fields.map((f) => [f.key, f.value ?? ''])))
const error = ref('')

function submit() {
  const out: Record<string, unknown> = {}
  for (const f of props.fields) {
    const raw = (values[f.key] ?? '').trim()
    if (!raw) {
      if (f.required) { error.value = t('explorer.actFieldBad', { field: f.label }); return }
      continue
    }
    if (f.type === 'number') {
      const n = Number(raw)
      if (!Number.isFinite(n)) { error.value = t('explorer.actFieldBad', { field: f.label }); return }
      out[f.key] = n
    } else if (f.type === 'json') {
      try { out[f.key] = JSON.parse(raw) } catch { error.value = t('explorer.actFieldBad', { field: f.label }); return }
    } else out[f.key] = raw
  }
  open.value = false
  props.onDone(out)
}

function cancel() {
  open.value = false
  props.onDone(undefined)
}
</script>

<template>
  <Modal :open="open" :title="title" :width="560" @update:open="(v: boolean) => !v && cancel()">
    <form class="form" @submit.prevent="submit">
      <template v-for="f in fields" :key="f.key">
        <label v-if="f.type === 'select'" class="lm-field">
          <span class="lm-label">{{ f.label }}</span>
          <select v-model="values[f.key]" class="lm-select"><option v-for="o in f.options" :key="o.value" :value="o.value">{{ o.label }}</option></select>
        </label>
        <div v-else-if="f.type === 'json'" class="lm-field">
          <span class="lm-label">{{ f.label }}<span v-if="f.required" class="req">*</span></span>
          <CodeEditor v-model="values[f.key]" height="140px" :placeholder="f.placeholder" />
        </div>
        <TextField v-else v-model="values[f.key]" :label="f.label + (f.required ? ' *' : '')" :type="f.type === 'number' ? 'number' : 'text'" mono :placeholder="f.placeholder || ''" />
      </template>
      <p v-if="error" class="err" role="alert">{{ error }}</p>
    </form>
    <template #footer>
      <Btn @click="cancel">{{ $t('common.cancel') }}</Btn>
      <Btn variant="primary" @click="submit">{{ $t('explorer.actPreview') }}</Btn>
    </template>
  </Modal>
</template>

<style scoped>
.form { display: flex; flex-direction: column; gap: 14px; }
.req { color: var(--danger); margin-left: 1px; }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; white-space: pre-wrap; }
</style>
