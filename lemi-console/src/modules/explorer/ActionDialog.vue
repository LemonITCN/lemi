<script setup lang="ts">
// 对象树上的管理动作（非关系库：删除、清空、改名、新建集合 / 键 / 索引、TTL、按模式删键、清空库…）：
// 填参数 → POST /connections/{cid}/actions 预览将执行的命令 → 确认后执行。危险动作要输入对象名，生产库再确认一次。
import { computed, onMounted, reactive, ref } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Btn from '@/components/ui/Btn.vue'
import TextField from '@/components/ui/TextField.vue'
import Icon from '@/components/icons/Icon.vue'
import SqlView from '@/components/code/SqlView.vue'
import { api } from '@/api/client'
import type { Conn } from '@/stores/conns'
import { useToast } from '@/stores/toast'
import { confirmDialog } from '@/lib/confirm'
import { actionFields, actionParams, confirmNameOf, DANGER_ACTIONS, type NavNode } from '@/lib/nav'
import { driverUI } from '@/drivers'
import { errorText, i18n } from '@/i18n'

const props = defineProps<{ conn: Conn; node: NavNode; action: string; lang: string }>()
const emit = defineEmits<{ close: []; done: [] }>()
const toast = useToast()
const t = i18n.global.t

interface Plan { statements: string[]; atomic: boolean; warnings: string[]; count?: number; applied?: number; failed_at?: number; error?: string }

const open = ref(true)
// 驱动可以登记自己的参数表单（例如 MongoDB 新建库要同时给集合名）
const fields = driverUI(props.conn.driver)?.actionFields?.(props.action, props.node) ?? actionFields(props.action, props.node)
const values = reactive<Record<string, string>>(Object.fromEntries(fields.map((f) => [f.key, f.value ?? ''])))
const step = ref<'form' | 'preview'>(fields.length ? 'form' : 'preview')
const plan = ref<Plan | null>(null)
const busy = ref(false)
const fieldErr = ref('')
const error = ref('')
const typed = ref('')

const danger = computed(() => DANGER_ACTIONS.has(props.action))
const expected = computed(() => confirmNameOf(props.node))
const title = computed(() => t('explorer.actTitle.' + props.action, { name: props.node.name }))
const fieldLabel = (k: string) => { const f = fields.find((x) => x.key === k); return t(f?.label || 'explorer.actField.' + k) }
const canRun = computed(() => !!plan.value && plan.value.statements.length > 0 && (!danger.value || typed.value.trim() === expected.value))

function body(execute: boolean, params: Record<string, unknown>) {
  const r = props.node.ref || {}
  const b: Record<string, unknown> = { action: props.action, db: r.db || '', table: r.table || '', params, execute }
  if (r.catalog) b.catalog = r.catalog
  return b
}

let params: Record<string, unknown> = {}

async function preview() {
  fieldErr.value = ''
  error.value = ''
  try {
    params = actionParams(fields, values)
  } catch (e: any) {
    fieldErr.value = t('explorer.actFieldBad', { field: fieldLabel(e.message) })
    return
  }
  busy.value = true
  try {
    plan.value = await api.post(`/connections/${props.conn.id}/actions`, body(false, params))
    step.value = 'preview'
  } catch (e) {
    if (fields.length) fieldErr.value = errorText(e)
    else error.value = errorText(e)
    if (!fields.length) step.value = 'preview'
  } finally {
    busy.value = false
  }
}

async function execute() {
  if (!canRun.value) return
  if (danger.value && props.conn.env === 'prod') {
    if (!(await confirmDialog({ title: t('dataio.prodDangerTitle'), message: t('explorer.actProdHint', { conn: props.conn.name }), danger: true, okText: t('common.confirm') }))) return
  }
  busy.value = true
  error.value = ''
  try {
    const r: Plan = await api.post(`/connections/${props.conn.id}/actions`, body(true, params))
    if ((r.failed_at ?? -1) >= 0) {
      error.value = t('explorer.actFailed', { n: (r.failed_at ?? 0) + 1, applied: r.applied ?? 0, err: r.error || '' })
      plan.value = { ...plan.value!, ...r }
      return
    }
    toast.success(t('explorer.actDone', { name: props.node.name }))
    emit('done')
    close()
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}

function close() {
  open.value = false
  emit('close')
}

onMounted(() => { if (!fields.length) preview() })
</script>

<template>
  <Modal :open="open" :title="title" :width="560" @update:open="(v: boolean) => !v && close()">
    <form v-if="step === 'form'" class="form" @submit.prevent="preview">
      <template v-for="f in fields" :key="f.key">
        <label v-if="f.type === 'select'" class="lm-field">
          <span class="lm-label">{{ fieldLabel(f.key) }}</span>
          <select v-model="values[f.key]" class="lm-select"><option v-for="o in f.options" :key="o" :value="o">{{ o }}</option></select>
        </label>
        <label v-else-if="f.type === 'textarea' || f.type === 'json'" class="lm-field">
          <span class="lm-label">{{ fieldLabel(f.key) }}<span v-if="f.required" class="req">*</span></span>
          <textarea v-model="values[f.key]" class="lm-textarea lm-mono" rows="4" spellcheck="false" :placeholder="f.placeholder || ''" />
        </label>
        <TextField v-else v-model="values[f.key]" :label="fieldLabel(f.key) + (f.required ? ' *' : '')" :type="f.type === 'number' ? 'number' : 'text'" mono :placeholder="f.placeholder || ''" />
      </template>
      <p v-if="fieldErr" class="err" role="alert">{{ fieldErr }}</p>
    </form>

    <div v-else class="preview">
      <p v-if="busy && !plan && !error" class="lm-empty">{{ $t('common.loading') }}</p>
      <p v-for="(w, i) in plan?.warnings || []" :key="i" class="warn-line"><Icon name="warning" :size="14" />{{ w }}</p>
      <p v-if="plan && plan.count !== undefined && plan.count !== null" class="note"><Icon name="info" :size="14" />{{ $t('explorer.actCount', { n: plan.count }) }}</p>
      <p v-if="plan && !plan.atomic && plan.statements.length > 1" class="warn-line"><Icon name="warning" :size="14" />{{ $t('table.nonAtomic') }}</p>
      <SqlView v-if="plan?.statements.length" :code="plan.statements.join('\n')" :lang="lang" :line-numbers="false" wrap max-height="calc(40vh / var(--app-zoom))" />
      <p v-else-if="plan && !busy" class="note"><Icon name="info" :size="14" />{{ $t('explorer.actNothing') }}</p>
      <form v-if="danger && plan?.statements.length" @submit.prevent="execute">
        <TextField v-model="typed" :label="$t('explorer.actTypeName', { name: expected })" mono autocomplete="off" />
      </form>
      <p v-if="error" class="err" role="alert">{{ error }}</p>
    </div>

    <template #footer>
      <template v-if="step === 'form'">
        <Btn @click="close">{{ $t('common.cancel') }}</Btn>
        <Btn variant="primary" :loading="busy" @click="preview">{{ $t('explorer.actPreview') }}</Btn>
      </template>
      <template v-else>
        <Btn v-if="fields.length" variant="ghost" icon="chevron-left" :disabled="busy" @click="step = 'form'; error = ''">{{ $t('common.back') }}</Btn>
        <span class="lm-spacer" />
        <Btn @click="close">{{ $t('common.cancel') }}</Btn>
        <Btn :variant="danger || conn.env === 'prod' ? 'danger' : 'primary'" icon="play" :loading="busy && !!plan" :disabled="!canRun" @click="execute">{{ $t('explorer.actRun') }}</Btn>
      </template>
    </template>
  </Modal>
</template>

<style scoped>
.form { display: flex; flex-direction: column; gap: 14px; }
.req { color: var(--danger); margin-left: 1px; }
.preview { display: flex; flex-direction: column; gap: 10px; }
.note { display: flex; align-items: flex-start; gap: 6px; margin: 0; font-size: 12.5px; color: var(--text-2); line-height: 1.5; }
.note .lm-icon, .warn-line .lm-icon { margin-top: 2px; flex: none; }
.warn-line { display: flex; align-items: flex-start; gap: 6px; margin: 0; font-size: 13px; color: var(--warning); line-height: 1.5; }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; white-space: pre-wrap; }
</style>
