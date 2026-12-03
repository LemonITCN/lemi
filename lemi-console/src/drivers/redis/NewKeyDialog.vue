<script setup lang="ts">
// 新建键（对象树库节点与文件夹节点的 new_key，docs/drivers/redis.md §10）：键名（文件夹预填它的前缀）、类型、按类型的值、TTL；
// 先 /actions 预览将执行的命令，确认后执行，完成后打开新键。
import { computed, reactive, ref } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Btn from '@/components/ui/Btn.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import TextField from '@/components/ui/TextField.vue'
import Icon from '@/components/icons/Icon.vue'
import SqlView from '@/components/code/SqlView.vue'
import { api } from '@/api/client'
import type { Conn } from '@/stores/conns'
import type { NavNode } from '@/lib/nav'
import { useToast } from '@/stores/toast'
import { confirmDialog } from '@/lib/confirm'
import { errorText, i18n } from '@/i18n'
import { NEW_KEY_TYPES, newKeyValue, type PairRow } from './keyview'

const props = defineProps<{ conn: Conn; node: NavNode; onDone: (v?: { db: string; key: string }) => void }>()
const toast = useToast()
const t = i18n.global.t

interface Plan { statements: string[]; atomic: boolean; warnings: string[]; applied?: number; failed_at?: number; error?: string }

const open = ref(true)
const db = computed(() => props.node.ref?.db || props.node.name)
const name = ref(props.node.kind === 'folder' ? props.node.path[1] || '' : '')
const type = ref<string>('string')
const text = ref('')
const lines = ref('')
const pairs = reactive<PairRow[]>([{ a: '', b: '' }])
const ttl = ref('')
const step = ref<'form' | 'preview'>('form')
const plan = ref<Plan | null>(null)
const busy = ref(false)
const err = ref('')

const usesPairs = computed(() => type.value === 'hash' || type.value === 'stream' || type.value === 'zset')
const pairLabels = computed(() => (type.value === 'zset' ? [t('redis.newKey.memberPh'), t('redis.newKey.scorePh')] : [t('redis.newKey.fieldPh'), t('redis.newKey.valuePh')]))

let params: Record<string, unknown> = {}

function build(): Record<string, unknown> | null {
  if (!name.value) { err.value = t('redis.newKey.needName'); return null }
  let value: string
  try {
    value = newKeyValue(type.value, { text: text.value, pairs, lines: lines.value })
  } catch (e: any) {
    err.value = t(e.message)
    return null
  }
  const p: Record<string, unknown> = { name: name.value, type: type.value, value }
  const s = ttl.value.trim()
  if (s) {
    const n = Number(s)
    if (!Number.isInteger(n) || (n <= 0 && n !== -1)) { err.value = t('redis.key.badTtl'); return null }
    if (n > 0) p.ttl = n
  }
  return p
}

function body(execute: boolean) {
  return { action: 'new_key', db: db.value, table: props.node.ref?.table || '', params, execute }
}

async function preview() {
  err.value = ''
  const p = build()
  if (!p) return
  params = p
  busy.value = true
  try {
    plan.value = await api.post(`/connections/${props.conn.id}/actions`, body(false))
    step.value = 'preview'
  } catch (e) {
    err.value = errorText(e)
  } finally {
    busy.value = false
  }
}

async function run() {
  if (props.conn.env === 'prod' && !(await confirmDialog({ title: t('dataio.prodDangerTitle'), message: t('explorer.actProdHint', { conn: props.conn.name }), danger: true, okText: t('common.confirm') }))) return
  busy.value = true
  err.value = ''
  try {
    const r: Plan = await api.post(`/connections/${props.conn.id}/actions`, body(true))
    if ((r.failed_at ?? -1) >= 0) {
      err.value = t('explorer.actFailed', { n: (r.failed_at ?? 0) + 1, applied: r.applied ?? 0, err: r.error || '' })
      return
    }
    toast.success(t('redis.newKey.created', { name: name.value }))
    close({ db: db.value, key: name.value })
  } catch (e) {
    err.value = errorText(e)
  } finally {
    busy.value = false
  }
}

function close(v?: { db: string; key: string }) {
  open.value = false
  props.onDone(v)
}
</script>

<template>
  <Modal :open="open" :title="$t('redis.newKey.title', { db: 'db' + db })" :width="600" @update:open="(v: boolean) => !v && close()">
    <form v-if="step === 'form'" class="form" @submit.prevent="preview">
      <div class="row2">
        <TextField v-model="name" :label="$t('redis.newKey.name')" mono autofocus />
        <label class="lm-field">
          <span class="lm-label">{{ $t('redis.newKey.type') }}</span>
          <select v-model="type" class="lm-select">
            <option v-for="x in NEW_KEY_TYPES" :key="x" :value="x">{{ $t('redis.kind.' + (x === 'ReJSON-RL' ? 'json' : x), { type: x }) }}</option>
          </select>
        </label>
      </div>
      <label v-if="type === 'string' || type === 'ReJSON-RL'" class="lm-field">
        <span class="lm-label">{{ $t('redis.newKey.value') }}</span>
        <textarea v-model="text" class="lm-textarea lm-mono" rows="7" spellcheck="false" :placeholder="type === 'ReJSON-RL' ? '{&quot;name&quot;: &quot;alice&quot;}' : ''" />
      </label>
      <label v-else-if="type === 'list' || type === 'set'" class="lm-field">
        <span class="lm-label">{{ $t('redis.newKey.value') }}</span>
        <textarea v-model="lines" class="lm-textarea lm-mono" rows="7" spellcheck="false" :placeholder="$t('redis.newKey.linesPh')" />
      </label>
      <div v-else-if="usesPairs" class="lm-field">
        <span class="lm-label">{{ $t('redis.newKey.value') }}</span>
        <div class="pairs">
          <div v-for="(r, i) in pairs" :key="i" class="pair">
            <input v-model="r.a" class="lm-select lm-mono" :placeholder="pairLabels[0]" spellcheck="false" />
            <input v-model="r.b" class="lm-select lm-mono" :placeholder="pairLabels[1]" spellcheck="false" />
            <IconBtn icon="close" :size="14" :label="$t('common.delete')" :disabled="pairs.length < 2" @click="pairs.splice(i, 1)" />
          </div>
          <button type="button" class="addrow" @click="pairs.push({ a: '', b: '' })"><Icon name="plus" :size="13" />{{ $t('redis.newKey.addRow') }}</button>
        </div>
      </div>
      <TextField v-model="ttl" :label="$t('redis.newKey.ttl')" type="number" mono :placeholder="$t('redis.newKey.ttlPh')" />
      <p v-if="err" class="err" role="alert">{{ err }}</p>
    </form>

    <div v-else class="preview">
      <p v-for="(w, i) in plan?.warnings || []" :key="i" class="warn-line"><Icon name="warning" :size="14" />{{ w }}</p>
      <p v-if="plan && !plan.atomic && plan.statements.length > 1" class="warn-line"><Icon name="warning" :size="14" />{{ $t('table.nonAtomic') }}</p>
      <SqlView v-if="plan?.statements.length" :code="plan.statements.join('\n')" lang="redis" :line-numbers="false" wrap max-height="calc(40vh / var(--app-zoom))" />
      <p v-if="err" class="err" role="alert">{{ err }}</p>
    </div>

    <template #footer>
      <template v-if="step === 'form'">
        <Btn @click="close()">{{ $t('common.cancel') }}</Btn>
        <Btn variant="primary" :loading="busy" @click="preview">{{ $t('explorer.actPreview') }}</Btn>
      </template>
      <template v-else>
        <Btn variant="ghost" icon="chevron-left" :disabled="busy" @click="step = 'form'; err = ''">{{ $t('common.back') }}</Btn>
        <span class="lm-spacer" />
        <Btn @click="close()">{{ $t('common.cancel') }}</Btn>
        <Btn :variant="conn.env === 'prod' ? 'danger' : 'primary'" icon="play" :loading="busy" :disabled="!plan?.statements.length" @click="run">{{ $t('redis.newKey.create') }}</Btn>
      </template>
    </template>
  </Modal>
</template>

<style scoped>
.form { display: flex; flex-direction: column; gap: 14px; }
.row2 { display: grid; grid-template-columns: minmax(0, 1.6fr) minmax(0, 1fr); gap: 12px; }
.pairs { display: flex; flex-direction: column; gap: 6px; }
.pair { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.4fr) 28px; gap: 6px; align-items: center; }
.addrow { display: inline-flex; align-items: center; gap: 4px; align-self: flex-start; height: 28px; padding: 0 10px; border: 1px dashed var(--border-strong); border-radius: var(--radius-m); background: none; font-size: 12.5px; color: var(--text-2); }
.addrow:hover { color: var(--accent); border-color: var(--accent); }
.preview { display: flex; flex-direction: column; gap: 10px; }
.warn-line { display: flex; align-items: flex-start; gap: 6px; margin: 0; font-size: 13px; color: var(--warning); line-height: 1.5; }
.warn-line .lm-icon { margin-top: 2px; flex: none; }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; white-space: pre-wrap; }
@media (max-width: 760px) { .row2 { grid-template-columns: 1fr; } }
</style>
