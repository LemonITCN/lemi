<script setup lang="ts">
// 整篇文档编辑器（docs/drivers/elasticsearch.md §6）：POST /data/cell 取整篇 _source → JSON 编辑 → 与原文按顶层字段比较，
// 改动的字段放进 set（原值放进 old，乐观并发），删掉的字段为 {"$none": true} → POST /data/apply 先预览再提交。
import { computed, onMounted, ref } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Btn from '@/components/ui/Btn.vue'
import Icon from '@/components/icons/Icon.vue'
import SqlView from '@/components/code/SqlView.vue'
import CodeEditor from './CodeEditor.vue'
import { api } from '@/api/client'
import type { Conn } from '@/stores/conns'
import { useToast } from '@/stores/toast'
import { confirmDialog } from '@/lib/confirm'
import { isJsonCell } from '@/lib/cells'
import { errorText, i18n } from '@/i18n'
import { docChanges } from './docdiff'

const props = defineProps<{ conn: Conn; db: string; table: string; catalog?: string; key: Record<string, string>; editable: boolean; onDone: (v?: boolean) => void }>()
const toast = useToast()
const t = i18n.global.t

const open = ref(true)
const text = ref('')
const loading = ref(true)
const busy = ref(false)
const error = ref('')
const statements = ref<string[] | null>(null)
let original: Record<string, unknown> | null = null
let saved = false

const title = computed(() => t('es.doc.title', { id: props.key._id }))

function body(extra: Record<string, unknown>) {
  const b: Record<string, unknown> = { db: props.db, table: props.table, ...extra }
  if (props.catalog) b.catalog = props.catalog
  return b
}

onMounted(async () => {
  try {
    const r = await api.post(`/connections/${props.conn.id}/data/cell`, body({ column: '_source', key: props.key }))
    const v = r.value
    if (isJsonCell(v) && v.$json && typeof v.$json === 'object' && !Array.isArray(v.$json)) {
      original = v.$json as Record<string, unknown>
      text.value = JSON.stringify(original, null, 2)
    } else if (v && typeof v === 'object' && '$trunc' in v) {
      error.value = t('es.doc.tooLarge')
    } else {
      error.value = t('es.doc.notObject')
    }
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
})

/** 解析编辑后的文本并算出修改；不合法时返回 null 并给出错误。 */
function changes() {
  error.value = ''
  let next: unknown
  try { next = JSON.parse(text.value) } catch { error.value = t('es.doc.invalid'); return null }
  if (!next || typeof next !== 'object' || Array.isArray(next)) { error.value = t('es.doc.notObject'); return null }
  const ch = docChanges(original || {}, next as Record<string, unknown>)
  if (!ch) { error.value = t('es.doc.noChange'); return null }
  return ch
}

async function preview() {
  const ch = changes()
  if (!ch) return
  busy.value = true
  try {
    const r = await api.post(`/connections/${props.conn.id}/data/apply`, body({ changes: [{ op: 'update', key: props.key, ...ch }], dry_run: true }))
    statements.value = r.statements || []
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}

async function submit() {
  const ch = changes()
  if (!ch) return
  if (props.conn.env === 'prod' && !(await confirmDialog({ title: t('table.prodTitle'), message: t('table.prodHint', { n: 1, name: props.conn.name }), danger: true, okText: t('table.submit') }))) return
  busy.value = true
  try {
    const r = await api.post(`/connections/${props.conn.id}/data/apply`, body({ changes: [{ op: 'update', key: props.key, ...ch }] }))
    if ((r.failed_at ?? -1) >= 0) {
      error.value = r.error || t('table.applyFailedNone', { n: 1, err: '' })
      return
    }
    saved = true
    toast.success(t('es.doc.saved'))
    close()
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}

function close() {
  open.value = false
  props.onDone(saved)
}
</script>

<template>
  <Modal :open="open" :title="title" :width="760" @update:open="(v: boolean) => !v && close()">
    <div class="de">
      <div class="where lm-faint lm-mono lm-ellipsis">{{ [key._index || table, key._routing ? 'routing=' + key._routing : ''].filter(Boolean).join(' · ') }}</div>
      <p v-if="loading" class="lm-empty">{{ $t('common.loading') }}</p>
      <template v-else-if="original">
        <p v-if="!editable" class="note"><Icon name="lock" :size="14" />{{ $t('es.doc.readOnly') }}</p>
        <CodeEditor v-model="text" :readonly="!editable" height="calc(48vh / var(--app-zoom))" />
        <SqlView v-if="statements && statements.length" :code="statements.join('\n\n')" lang="es" :line-numbers="false" wrap max-height="calc(20vh / var(--app-zoom))" />
      </template>
      <p v-if="error" class="err" role="alert">{{ error }}</p>
    </div>
    <template #footer>
      <Btn @click="close">{{ editable ? $t('common.cancel') : $t('common.close') }}</Btn>
      <template v-if="editable && original">
        <Btn icon="code" :disabled="busy" @click="preview">{{ $t('es.doc.preview') }}</Btn>
        <Btn variant="primary" icon="check" :loading="busy" @click="submit">{{ $t('es.doc.submit') }}</Btn>
      </template>
    </template>
  </Modal>
</template>

<style scoped>
.de { display: flex; flex-direction: column; gap: 10px; min-width: 0; }
.where { font-size: 12px; }
.note { display: flex; align-items: center; gap: 6px; margin: 0; font-size: 12.5px; color: var(--text-2); }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; word-break: break-word; white-space: pre-wrap; }
</style>
