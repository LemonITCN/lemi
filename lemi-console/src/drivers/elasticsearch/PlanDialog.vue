<script setup lang="ts">
// 先预览后执行（POST /designer 或 /actions，docs/drivers/elasticsearch.md §8）：打开即预览将执行的请求，确认后执行；
// 执行结果里有 result（新建 API Key、reindex 的任务 ID）时在这里显示一次。完成时 onDone 收到执行响应，取消时收到 undefined。
import { computed, onMounted, ref } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Btn from '@/components/ui/Btn.vue'
import Icon from '@/components/icons/Icon.vue'
import TextField from '@/components/ui/TextField.vue'
import SqlView from '@/components/code/SqlView.vue'
import { api } from '@/api/client'
import type { Conn } from '@/stores/conns'
import { useToast } from '@/stores/toast'
import { confirmDialog } from '@/lib/confirm'
import { compactJSON } from '@/lib/cells'
import { errorText, i18n } from '@/i18n'

interface Plan { statements: string[]; atomic: boolean; warnings: string[]; count?: number; applied?: number; failed_at?: number; error?: string; result?: Record<string, unknown> }

const props = defineProps<{
  conn: Conn
  title: string
  /** /designer 或 /actions */
  path: '/designer' | '/actions'
  /** 请求体（不含 execute） */
  body: Record<string, unknown>
  /** 危险操作：执行按钮为红色，需要输入 confirmName */
  danger?: boolean
  confirmName?: string
  onDone: (r?: Plan) => void
}>()
const toast = useToast()
const t = i18n.global.t

const open = ref(true)
const plan = ref<Plan | null>(null)
const busy = ref(false)
const error = ref('')
const typed = ref('')
const result = ref<Record<string, unknown> | null>(null)
let finished: Plan | undefined

const canRun = computed(() => !!plan.value && plan.value.statements.length > 0 && (!props.confirmName || typed.value.trim() === props.confirmName))
const resultRows = computed(() => Object.entries(result.value || {}).map(([k, v]) => [k, typeof v === 'string' ? v : compactJSON(v)] as [string, string]))
/** 结果只有后台任务 ID（reindex）：不是只显示一次的密钥 */
const taskOnly = computed(() => !!result.value && Object.keys(result.value).length === 1 && 'task' in result.value)

async function preview() {
  busy.value = true
  error.value = ''
  try {
    plan.value = await api.post(`/connections/${props.conn.id}${props.path}`, { ...props.body, execute: false })
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}

async function execute() {
  if (!canRun.value) return
  if (props.conn.env === 'prod' && !(await confirmDialog({ title: t('dataio.prodDangerTitle'), message: t('explorer.actProdHint', { conn: props.conn.name }), danger: true, okText: t('common.confirm') }))) return
  busy.value = true
  error.value = ''
  try {
    const r: Plan = await api.post(`/connections/${props.conn.id}${props.path}`, { ...props.body, execute: true })
    if ((r.failed_at ?? -1) >= 0) {
      error.value = t('explorer.actFailed', { n: (r.failed_at ?? 0) + 1, applied: r.applied ?? 0, err: r.error || '' })
      plan.value = { ...plan.value!, ...r }
      finished = r
      return
    }
    finished = r
    if (r.result && typeof r.result === 'object' && Object.keys(r.result).length) {
      result.value = r.result
      return
    }
    toast.success(t('explorer.actDone', { name: props.title }))
    close()
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}

function close() {
  open.value = false
  props.onDone(finished)
}

onMounted(preview)
</script>

<template>
  <Modal :open="open" :title="title" :width="620" @update:open="(v: boolean) => !v && close()">
    <div class="pd">
      <template v-if="result">
        <p v-if="taskOnly" class="note"><Icon name="info" :size="14" />{{ $t('es.plan.task', { task: String(result.task) }) }}</p>
        <p v-else class="note"><Icon name="info" :size="14" />{{ $t('es.plan.resultHint') }}</p>
        <div class="kv">
          <template v-for="[k, v] in resultRows" :key="k">
            <span class="lm-faint">{{ k }}</span><code class="lm-mono">{{ v }}</code>
          </template>
        </div>
      </template>
      <template v-else>
        <p v-if="busy && !plan && !error" class="lm-empty">{{ $t('common.loading') }}</p>
        <p v-for="(w, i) in plan?.warnings || []" :key="i" class="warn-line"><Icon name="warning" :size="14" />{{ w }}</p>
        <p v-if="plan && plan.count !== undefined && plan.count !== null" class="note"><Icon name="info" :size="14" />{{ $t('explorer.actCount', { n: plan.count }) }}</p>
        <p v-if="plan && !plan.atomic && plan.statements.length > 1" class="warn-line"><Icon name="warning" :size="14" />{{ $t('table.nonAtomic') }}</p>
        <SqlView v-if="plan?.statements.length" :code="plan.statements.join('\n\n')" lang="es" :line-numbers="false" wrap max-height="calc(46vh / var(--app-zoom))" />
        <p v-else-if="plan && !busy" class="note"><Icon name="info" :size="14" />{{ $t('explorer.actNothing') }}</p>
        <form v-if="confirmName && plan?.statements.length" @submit.prevent="execute">
          <TextField v-model="typed" :label="$t('explorer.actTypeName', { name: confirmName })" mono autocomplete="off" />
        </form>
      </template>
      <p v-if="error" class="err" role="alert">{{ error }}</p>
    </div>
    <template #footer>
      <template v-if="result">
        <Btn variant="primary" @click="close">{{ $t('common.done') }}</Btn>
      </template>
      <template v-else>
        <Btn @click="close">{{ $t('common.cancel') }}</Btn>
        <Btn :variant="danger || conn.env === 'prod' ? 'danger' : 'primary'" icon="play" :loading="busy && !!plan" :disabled="!canRun || !!finished" @click="execute">{{ $t('explorer.actRun') }}</Btn>
      </template>
    </template>
  </Modal>
</template>

<style scoped>
.pd { display: flex; flex-direction: column; gap: 10px; }
.note { display: flex; align-items: flex-start; gap: 6px; margin: 0; font-size: 12.5px; color: var(--text-2); line-height: 1.5; }
.note .lm-icon, .warn-line .lm-icon { margin-top: 2px; flex: none; }
.warn-line { display: flex; align-items: flex-start; gap: 6px; margin: 0; font-size: 13px; color: var(--warning); line-height: 1.5; }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; white-space: pre-wrap; }
.kv { display: grid; grid-template-columns: auto 1fr; gap: 6px 12px; align-items: baseline; font-size: 13px; }
.kv code { word-break: break-all; user-select: all; padding: 4px 6px; border-radius: 4px; background: var(--bg-sunken); }
</style>
