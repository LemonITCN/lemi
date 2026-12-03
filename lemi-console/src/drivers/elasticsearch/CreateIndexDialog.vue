<script setup lang="ts">
// 新建索引（docs/drivers/elasticsearch.md §8.1）：名称、主分片与副本、映射（可从已有索引复制）、别名、其他设置 →
// POST /designer {db: "_", table: "", spec: {kind: "index", name, mappings, settings, aliases}} 先预览再执行。成功时 onDone(true)。
import { onMounted, ref } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Btn from '@/components/ui/Btn.vue'
import TextField from '@/components/ui/TextField.vue'
import CodeEditor from './CodeEditor.vue'
import type { Conn } from '@/stores/conns'
import { fetchCollection, fetchCompletion } from '@/lib/meta'
import { errorText, i18n } from '@/i18n'
import { openPlan } from './ui'
import { indexNameOK, parseObject, splitNames } from './forms'

const props = defineProps<{ conn: Conn; onDone: (v?: boolean) => void }>()
const t = i18n.global.t

const open = ref(true)
const name = ref('')
const shards = ref('1')
const replicas = ref('1')
const mappings = ref('{\n  "properties": {\n  }\n}')
const aliases = ref('')
const settings = ref('')
const copyFrom = ref('')
const known = ref<string[]>([])
const error = ref('')
const busy = ref(false)

onMounted(async () => {
  try { known.value = Object.keys(await fetchCompletion(props.conn.id, '_')).sort() } catch { /* 没有也能建 */ }
})

async function copyMapping() {
  if (!copyFrom.value) return
  error.value = ''
  try {
    const ci = await fetchCollection(props.conn.id, '_', copyFrom.value)
    mappings.value = JSON.stringify(ci.mapping || { properties: {} }, null, 2)
  } catch (e) {
    error.value = t('es.create.loadMapping', { err: errorText(e) })
  }
}

async function submit() {
  error.value = ''
  const n = name.value.trim()
  if (!indexNameOK(n)) { error.value = t('es.create.nameBad'); return }
  const m = parseObject(mappings.value, true)
  if (m === undefined) { error.value = t('es.create.jsonBad', { field: t('es.create.mappings') }); return }
  const extra = parseObject(settings.value, true)
  if (extra === undefined) { error.value = t('es.create.jsonBad', { field: t('es.create.settings') }); return }
  const s: Record<string, unknown> = { ...(extra || {}) }
  const sh = Number(shards.value)
  const rp = Number(replicas.value)
  if (shards.value.trim() && Number.isInteger(sh) && sh > 0) s['index.number_of_shards'] = sh
  if (replicas.value.trim() && Number.isInteger(rp) && rp >= 0) s['index.number_of_replicas'] = rp
  const spec: Record<string, unknown> = { kind: 'index', name: n, mappings: m || {}, settings: s }
  const al = splitNames(aliases.value)
  if (al.length) spec.aliases = Object.fromEntries(al.map((a) => [a, {}]))
  busy.value = true
  try {
    const r = await openPlan({ conn: props.conn, title: t('es.create.title') + ' · ' + n, path: '/designer', body: { db: '_', table: '', spec } })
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
  <Modal :open="open" :title="$t('es.create.title')" :width="640" @update:open="(v: boolean) => !v && close(false)">
    <form class="form" @submit.prevent="submit">
      <TextField v-model="name" :label="$t('es.create.name') + ' *'" mono autofocus autocomplete="off" placeholder="logs-2026.12" />
      <div class="row">
        <TextField v-model="shards" :label="$t('es.create.shards')" type="number" mono />
        <TextField v-model="replicas" :label="$t('es.create.replicas')" type="number" mono />
      </div>
      <div class="lm-field">
        <span class="lm-label">{{ $t('es.create.mappings') }}</span>
        <div class="copy">
          <span class="lm-faint">{{ $t('es.create.copyFrom') }}</span>
          <select v-model="copyFrom" class="lm-select sel" @change="copyMapping">
            <option value="">{{ $t('es.create.copyNone') }}</option>
            <option v-for="k in known" :key="k" :value="k">{{ k }}</option>
          </select>
        </div>
        <CodeEditor v-model="mappings" height="200px" />
      </div>
      <TextField v-model="aliases" :label="$t('es.create.aliases')" mono placeholder="logs-read, logs-current" />
      <div class="lm-field">
        <span class="lm-label">{{ $t('es.create.settings') }}</span>
        <CodeEditor v-model="settings" height="96px" placeholder='{"index.refresh_interval": "30s"}' />
      </div>
      <p v-if="error" class="err" role="alert">{{ error }}</p>
    </form>
    <template #footer>
      <Btn @click="close(false)">{{ $t('common.cancel') }}</Btn>
      <Btn variant="primary" :loading="busy" @click="submit">{{ $t('explorer.actPreview') }}</Btn>
    </template>
  </Modal>
</template>

<style scoped>
.form { display: flex; flex-direction: column; gap: 14px; }
.row { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
.copy { display: flex; align-items: center; gap: 8px; font-size: 12.5px; margin-bottom: 6px; }
.sel { max-width: 260px; height: 28px; }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; white-space: pre-wrap; }
</style>
