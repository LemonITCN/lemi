<script setup lang="ts">
// 清空逻辑库（对象树库节点的 flush，docs/drivers/redis.md §10）：先 /actions 预览得到键数与将执行的 FLUSHDB，
// 输入 db<库号> 确认后执行；生产库再确认一次。
import { computed, onMounted, ref } from 'vue'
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
const label = computed(() => 'db' + db.value)
const plan = ref<Plan | null>(null)
const typed = ref('')
const busy = ref(false)
const err = ref('')

const body = (execute: boolean) => ({ action: 'flush', db: db.value, table: '', execute })
const canRun = computed(() => !!plan.value?.statements.length && typed.value.trim() === label.value)

onMounted(async () => {
  busy.value = true
  try {
    plan.value = await api.post(`/connections/${props.conn.id}/actions`, body(false))
  } catch (e) {
    err.value = errorText(e)
  } finally {
    busy.value = false
  }
})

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
    toast.success(t('redis.flush.done', { db: label.value }))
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
  <Modal :open="open" :title="$t('redis.flush.title', { db: label })" :width="520" @update:open="(v: boolean) => !v && close()">
    <div class="fl">
      <p v-if="busy && !plan" class="lm-faint">{{ $t('common.loading') }}</p>
      <template v-if="plan">
        <p class="count"><Icon name="warning" :size="15" />{{ $t('redis.flush.keys', { db: label, n: (plan.count ?? 0).toLocaleString() }) }}</p>
        <p v-for="(w, i) in plan.warnings || []" :key="i" class="note">{{ w }}</p>
        <SqlView v-if="plan.statements.length" :code="plan.statements.join('\n')" lang="redis" :line-numbers="false" wrap max-height="calc(20vh / var(--app-zoom))" />
        <form @submit.prevent="run">
          <TextField v-model="typed" :label="$t('redis.flush.confirm', { db: label })" mono autofocus autocomplete="off" />
        </form>
      </template>
      <p v-if="err" class="err" role="alert">{{ err }}</p>
    </div>
    <template #footer>
      <Btn @click="close()">{{ $t('common.cancel') }}</Btn>
      <Btn variant="danger" icon="trash" :loading="busy && !!plan" :disabled="!canRun" @click="run">{{ $t('redis.flush.run') }}</Btn>
    </template>
  </Modal>
</template>

<style scoped>
.fl { display: flex; flex-direction: column; gap: 12px; }
.count { display: flex; align-items: center; gap: 6px; margin: 0; font-size: 13.5px; font-weight: 600; color: var(--danger); }
.note { margin: 0; font-size: 12.5px; color: var(--text-2); line-height: 1.5; }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; white-space: pre-wrap; }
</style>
