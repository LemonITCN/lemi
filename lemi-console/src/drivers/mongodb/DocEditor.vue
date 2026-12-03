<script setup lang="ts">
// MongoDB 整篇文档编辑器（docs/drivers/mongodb.md §7.3），用 openDialog 打开：
//   edit / view：POST /data/cell（column 为空）原样取回整篇文档的 JSON 文本（不经过 JSON.parse，字段顺序与数字原文都不变），
//               保存时提交 replace（args.old 为取回时的紧凑原文，整篇比较做乐观并发，别人改过就报冲突）；
//   copy：取回后去掉 _id，按新增保存；insert：空文档。新增提交 insert 的 args.doc。
// 编辑器里只认标准 JSON（Extended JSON 的 $oid、$date、$numberLong 等包装照常写），不合法时标出行列。
import { computed, nextTick, onMounted, ref } from 'vue'
import Btn from '@/components/ui/Btn.vue'
import Modal from '@/components/ui/Modal.vue'
import Icon from '@/components/icons/Icon.vue'
import SqlView from '@/components/code/SqlView.vue'
import CodeEditor from './CodeEditor.vue'
import { api, ApiError } from '@/api/client'
import type { Conn } from '@/stores/conns'
import type { Cell } from '@/lib/meta'
import { useToast } from '@/stores/toast'
import { confirmDialog } from '@/lib/confirm'
import { displayText } from '@/modules/grid/model'
import { errorText, i18n } from '@/i18n'
import { JSONSyntaxError, parseOrdered, printOrdered, topField, type JNode } from './ordered'
import type { DocMode } from './ui'

const props = defineProps<{ conn: Conn; db: string; table: string; catalog?: string; mode: DocMode; docKey?: Record<string, Cell>; onDone: (saved?: boolean) => void }>()
const toast = useToast()
const t = i18n.global.t

const open = ref(true)
const text = ref('')
const loading = ref(props.mode !== 'insert')
const busy = ref(false)
const error = ref('')
const statements = ref<string[] | null>(null)
const editor = ref<InstanceType<typeof CodeEditor>>()
let oldText = ''
let saved = false

const inserting = computed(() => props.mode === 'insert' || props.mode === 'copy')
const title = computed(() => {
  if (inserting.value) return t('mongodb.doc.insertTitle')
  const id = props.docKey?._id
  return t(props.mode === 'view' ? 'mongodb.doc.viewTitle' : 'mongodb.doc.editTitle', { id: id === undefined ? '' : displayText(id) })
})

function base(): Record<string, unknown> {
  const b: Record<string, unknown> = { db: props.db, table: props.table }
  if (props.catalog) b.catalog = props.catalog
  return b
}

function showSyntax(e: unknown) {
  if (e instanceof JSONSyntaxError) {
    error.value = t('mongodb.doc.syntax', { line: e.line, col: e.col, msg: e.message })
    editor.value?.goto(e.line, e.col)
  } else error.value = errorText(e)
}

onMounted(async () => {
  if (props.mode === 'insert') {
    text.value = '{\n  \n}'
    nextTick(() => editor.value?.goto(2, 3))
    return
  }
  try {
    // 原样取回 JSON 文本：响应体用保序解析，不经过 JSON.parse
    const res: Response = await api.post(`/connections/${props.conn.id}/data/cell`, { ...base(), column: '', key: props.docKey }, { raw: true })
    const body = await res.text()
    if (!res.ok) {
      let e: any = {}
      try { e = JSON.parse(body).error || {} } catch { /* 不是 JSON */ }
      throw new ApiError(res.status, e.code || 'http_' + res.status, e.message || `请求失败（${res.status}）`, e.extra)
    }
    const v = topField(parseOrdered(body), 'value')
    let doc: JNode | undefined = v && (topField(v, '$json') || v)
    if (!doc || doc.t !== 'o') throw new Error(t('mongodb.doc.notObject'))
    if (props.mode === 'copy') doc = { t: 'o', e: doc.e.filter(([, k]) => k !== '_id') }
    text.value = printOrdered(doc)
    oldText = printOrdered(doc, '')
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
  nextTick(() => editor.value?.focus())
})

/** 校验并生成变更；不合法时显示错误并定位，返回 null。 */
function change(): Record<string, unknown> | null {
  error.value = ''
  try {
    if (parseOrdered(text.value).t !== 'o') { error.value = t('mongodb.doc.notObject'); return null }
  } catch (e) {
    showSyntax(e)
    return null
  }
  if (inserting.value) return { op: 'insert', args: { doc: text.value } }
  return { op: 'replace', key: props.docKey, args: { doc: text.value, old: oldText } }
}

function format() {
  try {
    text.value = printOrdered(parseOrdered(text.value))
    error.value = ''
  } catch (e) { showSyntax(e) }
}

async function preview() {
  const ch = change()
  if (!ch) return
  busy.value = true
  try {
    const r = await api.post(`/connections/${props.conn.id}/data/apply`, { ...base(), changes: [ch], dry_run: true })
    statements.value = r.statements || []
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}

async function save() {
  const ch = change()
  if (!ch) return
  if (props.conn.env === 'prod' && !(await confirmDialog({ title: t('table.prodTitle'), message: t('table.prodHint', { n: 1, name: props.conn.name }), danger: true, okText: t('table.submit') }))) return
  busy.value = true
  try {
    const r = await api.post(`/connections/${props.conn.id}/data/apply`, { ...base(), changes: [ch] })
    if (r.failed_at >= 0) {
      error.value = r.error || ''
      return
    }
    toast.success(t('common.saved'))
    saved = true
    onOpen(false)
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}

function onOpen(v: boolean) {
  open.value = v
  if (!v) props.onDone(saved)
}
</script>

<template>
  <Modal :open="open" :title="title" :width="760" @update:open="onOpen">
    <div class="doc">
      <p v-if="loading" class="lm-empty">{{ $t('common.loading') }}</p>
      <CodeEditor v-else ref="editor" v-model="text" :readonly="mode === 'view'" height="min(56vh / var(--app-zoom), 520px)" @update:model-value="statements = null" />
      <div v-if="statements" class="pv">
        <SqlView :code="statements.join('\n')" lang="mongo" :line-numbers="false" wrap max-height="160px" />
      </div>
      <p v-if="error" class="err" role="alert"><Icon name="error" :size="14" />{{ error }}</p>
    </div>
    <template #footer>
      <Btn v-if="mode !== 'view'" variant="ghost" icon="format" :disabled="loading" @click="format">{{ $t('mongodb.doc.format') }}</Btn>
      <span class="lm-spacer" />
      <Btn @click="onOpen(false)">{{ mode === 'view' ? $t('common.close') : $t('common.cancel') }}</Btn>
      <template v-if="mode !== 'view'">
        <Btn icon="code" :disabled="loading" :loading="busy && !statements" @click="preview">{{ $t('table.previewCmd') }}</Btn>
        <Btn :variant="conn.env === 'prod' ? 'danger' : 'primary'" icon="check" :disabled="loading" :loading="busy" @click="save">{{ $t('common.save') }}</Btn>
      </template>
    </template>
  </Modal>
</template>

<style scoped>
.doc { display: flex; flex-direction: column; gap: 10px; }
.pv { border: 1px solid var(--border); border-radius: var(--radius-m); overflow: hidden; }
.err { margin: 0; padding: 8px 10px; border-radius: var(--radius-m); background: var(--danger-bg); color: var(--danger); font-size: 13px; display: flex; gap: 6px; align-items: flex-start; white-space: pre-wrap; word-break: break-word; }
.err .lm-icon { margin-top: 2px; flex: none; }
</style>
