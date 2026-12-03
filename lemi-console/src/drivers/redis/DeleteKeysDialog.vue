<script setup lang="ts">
// 按模式删除键（对象树库节点与文件夹节点的 delete_keys，docs/drivers/redis.md §10）：先 /actions 预览统计匹配数量与示例键，
// 输入匹配数量确认后执行（SCAN + UNLINK 逐批，不在同一事务里）；生产库再确认一次。改了模式要重新统计。
import { computed, ref, watch } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Btn from '@/components/ui/Btn.vue'
import TextField from '@/components/ui/TextField.vue'
import Icon from '@/components/icons/Icon.vue'
import SqlView from '@/components/code/SqlView.vue'
import { api } from '@/api/client'
import type { Conn } from '@/stores/conns'
import type { NavNode } from '@/lib/nav'
import { useToast } from '@/stores/toast'
import { confirmDialog } from '@/lib/confirm'
import { errorText, i18n } from '@/i18n'

const props = defineProps<{ conn: Conn; node: NavNode; onDone: (v?: boolean) => void }>()
const toast = useToast()
const t = i18n.global.t

interface Plan { statements: string[]; atomic: boolean; warnings: string[]; count?: number; applied?: number; failed_at?: number; error?: string }

const open = ref(true)
const db = computed(() => props.node.ref?.db || props.node.name)
const pattern = ref(props.node.kind === 'folder' ? props.node.ref?.table || '' : '')
const plan = ref<Plan | null>(null)
const counted = ref('')
const typed = ref('')
const busy = ref(false)
const err = ref('')

// 改了模式：之前的统计作废
watch(pattern, () => { plan.value = null; typed.value = '' })

const count = computed(() => plan.value?.count ?? 0)
const canRun = computed(() => !!plan.value && count.value > 0 && counted.value === pattern.value && typed.value.trim() === String(count.value))

function body(execute: boolean) {
  return { action: 'delete_keys', db: db.value, table: props.node.ref?.table || '', params: { pattern: pattern.value }, execute }
}

async function scan() {
  err.value = ''
  if (!pattern.value.trim()) { err.value = t('redis.deleteKeys.needPattern'); return }
  busy.value = true
  try {
    plan.value = await api.post(`/connections/${props.conn.id}/actions`, body(false))
    counted.value = pattern.value
  } catch (e) {
    err.value = errorText(e)
  } finally {
    busy.value = false
  }
}

async function run() {
  if (!canRun.value) return
  if (props.conn.env === 'prod' && !(await confirmDialog({ title: t('dataio.prodDangerTitle'), message: t('explorer.actProdHint', { conn: props.conn.name }), danger: true, okText: t('common.confirm') }))) return
  busy.value = true
  err.value = ''
  try {
    const r: Plan = await api.post(`/connections/${props.conn.id}/actions`, body(true))
    if ((r.failed_at ?? -1) >= 0) {
      err.value = t('explorer.actFailed', { n: (r.failed_at ?? 0) + 1, applied: r.applied ?? 0, err: r.error || '' })
      return
    }
    toast.success(t('redis.deleteKeys.done'))
    close(true)
  } catch (e) {
    err.value = errorText(e)
  } finally {
    busy.value = false
  }
}

function close(v?: boolean) {
  open.value = false
  props.onDone(v)
}
</script>

<template>
  <Modal :open="open" :title="$t('redis.deleteKeys.title', { db: 'db' + db })" :width="600" @update:open="(v: boolean) => !v && close()">
    <div class="dk">
      <form class="pat" @submit.prevent="scan">
        <TextField v-model="pattern" :label="$t('redis.deleteKeys.pattern')" mono autofocus :placeholder="$t('redis.deleteKeys.patternPh')" />
        <Btn :loading="busy && !plan" icon="search" @click="scan">{{ $t('redis.deleteKeys.scan') }}</Btn>
      </form>
      <template v-if="plan">
        <p class="count" :class="{ zero: !count }"><Icon :name="count ? 'warning' : 'info'" :size="15" />{{ count ? $t('redis.deleteKeys.count', { n: count.toLocaleString() }) : $t('redis.deleteKeys.none') }}</p>
        <p v-for="(w, i) in plan.warnings || []" :key="i" class="note">{{ w }}</p>
        <SqlView v-if="count && plan.statements.length" :code="plan.statements.join('\n')" lang="redis" :line-numbers="false" wrap max-height="calc(24vh / var(--app-zoom))" />
        <form v-if="count" @submit.prevent="run">
          <TextField v-model="typed" :label="$t('redis.deleteKeys.confirm', { n: count })" mono autocomplete="off" />
        </form>
      </template>
      <p v-if="err" class="err" role="alert">{{ err }}</p>
    </div>
    <template #footer>
      <Btn @click="close()">{{ $t('common.cancel') }}</Btn>
      <Btn variant="danger" icon="trash" :loading="busy && !!plan" :disabled="!canRun" @click="run">{{ $t('redis.deleteKeys.run') }}</Btn>
    </template>
  </Modal>
</template>

<style scoped>
.dk { display: flex; flex-direction: column; gap: 12px; }
.pat { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 8px; align-items: end; }
.count { display: flex; align-items: center; gap: 6px; margin: 0; font-size: 13.5px; font-weight: 600; color: var(--warning); }
.count.zero { color: var(--text-2); font-weight: 400; }
.note { margin: 0; font-size: 12.5px; color: var(--text-2); line-height: 1.5; word-break: break-all; }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; white-space: pre-wrap; }
</style>
