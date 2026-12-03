<script setup lang="ts">
// ReJSON 文档编辑：树（改值、改字段名、换类型、增删字段与元素）/ 文本（整篇 JSON）两种方式，保存时整篇写回（docs/drivers/redis.md §8.2）。
// 文档超过单元格上限时先只有截断的文本，「加载完整值」取完整文档后才能编辑。
import { computed, nextTick, ref, watch } from 'vue'
import Btn from '@/components/ui/Btn.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Segmented from '@/components/ui/Segmented.vue'
import Icon from '@/components/icons/Icon.vue'
import type { Cell } from '@/lib/meta'
import { isJsonCell } from '@/lib/cells'
import { isTrunc } from '@/modules/grid/model'
import { copyText } from '@/lib/clipboard'
import { useToast } from '@/stores/toast'
import { errorText, i18n } from '@/i18n'
import { appendAt, clone, convert, flatten, kindOf, parseScalar, pathId, removeAt, renameAt, scalarText, setAt, type JKind, type JPath, type JRow } from './jsonedit'

const props = defineProps<{ value: Cell | undefined; editable: boolean; loadFull: () => Promise<Cell>; saving?: boolean }>()
const emit = defineEmits<{ save: [doc: unknown, old: Cell | undefined]; dirty: [boolean] }>()
const toast = useToast()
const t = i18n.global.t

const base = ref<Cell | undefined>(props.value)
const doc = ref<unknown>(null)
const origText = ref('')
const mode = ref('tree')
const text = ref('')
const toggled = ref(new Set<string>())
const loading = ref(false)
const editing = ref<{ id: string; field: 'key' | 'value'; text: string } | null>(null)
const editor = ref<HTMLInputElement[]>()

const partial = computed(() => isTrunc(base.value))
const docText = computed(() => JSON.stringify(doc.value))
const dirty = computed(() => (mode.value === 'text' ? normalized(text.value) !== origText.value : docText.value !== origText.value))
watch(dirty, (d) => emit('dirty', d))

function normalized(s: string): string {
  try { return JSON.stringify(JSON.parse(s)) } catch { return '\u0000invalid' }
}

function reset() {
  const v = base.value
  doc.value = isJsonCell(v) ? clone(v.$json) : null
  origText.value = JSON.stringify(doc.value)
  text.value = JSON.stringify(doc.value, null, 2)
  editing.value = null
}
watch(() => props.value, (v) => { base.value = v; reset() }, { immediate: true })

const rows = computed<JRow[]>(() => flatten(doc.value, toggled.value))
const textError = computed(() => {
  if (mode.value !== 'text') return ''
  try { JSON.parse(text.value); return '' } catch (e: any) { return e.message }
})

function switchMode(m: string) {
  if (m === mode.value) return
  if (m === 'tree') {
    if (textError.value) { toast.error(t('redis.json.badJson', { err: textError.value })); return }
    doc.value = JSON.parse(text.value)
  } else {
    text.value = JSON.stringify(doc.value, null, 2)
  }
  mode.value = m
}

function toggle(r: JRow) {
  const s = new Set(toggled.value)
  if (s.has(r.id)) s.delete(r.id)
  else s.add(r.id)
  toggled.value = s
}

async function startEdit(r: JRow, field: 'key' | 'value') {
  if (!props.editable) return
  if (field === 'value' && (r.kind === 'object' || r.kind === 'array' || r.kind === 'null' || r.kind === 'boolean')) return
  if (field === 'key' && typeof r.key !== 'string') return
  editing.value = { id: r.id, field, text: field === 'key' ? String(r.key) : scalarText(r.value) }
  await nextTick()
  editor.value?.[0]?.focus()
  editor.value?.[0]?.select()
}

function commit(r: JRow) {
  const e = editing.value
  if (!e || e.id !== r.id) return
  editing.value = null
  if (e.field === 'key') {
    if (e.text === r.key) return
    const next = renameAt(doc.value, r.path, e.text)
    if (next === null) { toast.error(t('redis.json.dupKey', { name: e.text })); return }
    doc.value = next
    return
  }
  const v = parseScalar(r.kind, e.text)
  if (v === undefined) { toast.error(t('redis.json.badNumber')); return }
  doc.value = setAt(doc.value, r.path, v)
}

function onEditKey(ev: KeyboardEvent, r: JRow) {
  if (ev.key === 'Enter') { ev.preventDefault(); commit(r) }
  else if (ev.key === 'Escape') { ev.preventDefault(); editing.value = null }
}

function setKind(r: JRow, k: string) { doc.value = setAt(doc.value, r.path, convert(r.value, k as JKind)) }
function setBool(r: JRow, v: string) { doc.value = setAt(doc.value, r.path, v === 'true') }
function remove(r: JRow) { doc.value = removeAt(doc.value, r.path) }

async function add(r: JRow) {
  const res = appendAt(doc.value, r.path)
  doc.value = res.doc
  // 确保父节点展开，然后编辑新字段的名字（对象）或值（数组）
  if (!r.open) toggle(r)
  await nextTick()
  const nr = rows.value.find((x) => x.id === pathId(res.path as JPath))
  if (nr) startEdit(nr, kindOf(r.value) === 'object' ? 'key' : 'value')
}

async function loadAll() {
  loading.value = true
  try {
    base.value = await props.loadFull()
    reset()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    loading.value = false
  }
}

function save() {
  if (partial.value || !dirty.value) return
  let out: unknown = doc.value
  if (mode.value === 'text') {
    if (textError.value) { toast.error(t('redis.json.badJson', { err: textError.value })); return }
    out = JSON.parse(text.value)
  }
  emit('save', out, base.value)
}

async function copy() { if (await copyText(mode.value === 'text' ? text.value : JSON.stringify(doc.value, null, 2))) toast.success(t('common.copied')) }

const KINDS: JKind[] = ['object', 'array', 'string', 'number', 'boolean', 'null']
const kindLabel = (k: string) => t('redis.json.kinds.' + k)
function preview(r: JRow): string {
  if (r.kind === 'array') return `[${r.size}]`
  if (r.kind === 'object') return `{${r.size}}`
  if (r.kind === 'string') return JSON.stringify(r.value).slice(0, 2000)
  return scalarText(r.value)
}
</script>

<template>
  <div class="je">
    <div class="bar">
      <Segmented :model-value="mode" :options="[{ value: 'tree', label: $t('redis.json.tree') }, { value: 'text', label: $t('redis.json.text') }]" @update:model-value="switchMode" />
      <span class="lm-spacer" />
      <IconBtn icon="copy" :size="15" :label="$t('common.copy')" @click="copy" />
    </div>
    <div v-if="partial" class="partial">
      <Icon name="warning" :size="14" />
      <span>{{ $t('redis.json.partial') }}</span>
      <Btn size="sm" :loading="loading" @click="loadAll">{{ $t('redis.string.loadFull') }}</Btn>
    </div>
    <pre v-if="partial" class="raw">{{ (base as any)?.$trunc }}</pre>
    <textarea v-else-if="mode === 'text'" v-model="text" class="ta" :readonly="!editable" spellcheck="false" />
    <div v-else class="tree" role="tree">
      <div v-for="r in rows" :key="r.id" class="row" :style="{ paddingLeft: 8 + r.depth * 16 + 'px' }">
        <button v-if="r.kind === 'object' || r.kind === 'array'" class="tw" type="button" @click="toggle(r)"><Icon :name="r.open ? 'chevron-down' : 'chevron-right'" :size="12" /></button>
        <span v-else class="tw" />
        <template v-if="r.key !== null">
          <input v-if="editing?.id === r.id && editing.field === 'key'" ref="editor" v-model="editing.text" class="ed key" spellcheck="false" @keydown="onEditKey($event, r)" @blur="commit(r)" />
          <span v-else class="k" :class="{ idx: typeof r.key === 'number', ro: !editable || typeof r.key === 'number' }" @dblclick="startEdit(r, 'key')">{{ r.key }}</span>
          <span class="colon">:</span>
        </template>
        <input v-if="editing?.id === r.id && editing.field === 'value'" ref="editor" v-model="editing.text" class="ed" spellcheck="false" @keydown="onEditKey($event, r)" @blur="commit(r)" />
        <select v-else-if="r.kind === 'boolean' && editable" class="bool" :value="String(r.value)" @change="setBool(r, ($event.target as HTMLSelectElement).value)">
          <option value="true">true</option><option value="false">false</option>
        </select>
        <span v-else class="v" :class="r.kind" @dblclick="startEdit(r, 'value')">{{ preview(r) }}</span>
        <span class="lm-spacer" />
        <template v-if="editable">
          <select class="kind" :value="r.kind" :aria-label="$t('redis.json.type')" @change="setKind(r, ($event.target as HTMLSelectElement).value)">
            <option v-for="k in KINDS" :key="k" :value="k">{{ kindLabel(k) }}</option>
          </select>
          <IconBtn v-if="r.kind === 'object' || r.kind === 'array'" icon="plus" :size="13" :label="r.kind === 'object' ? $t('redis.json.addField') : $t('redis.json.addItem')" @click="add(r)" />
          <IconBtn v-if="r.path.length" icon="close" :size="13" :label="$t('redis.json.remove')" @click="remove(r)" />
        </template>
      </div>
    </div>
    <div v-if="textError && mode === 'text'" class="jerr">{{ textError }}</div>
    <div v-if="editable && !partial" class="foot">
      <Btn size="sm" variant="ghost" icon="undo" :disabled="!dirty" @click="reset">{{ $t('redis.string.revert') }}</Btn>
      <span class="lm-spacer" />
      <Btn size="sm" variant="primary" icon="check" :disabled="!dirty || (mode === 'text' && !!textError)" :loading="saving" @click="save">{{ $t('redis.string.save') }}</Btn>
    </div>
  </div>
</template>

<style scoped>
.je { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.bar { flex: none; display: flex; align-items: center; gap: 4px; padding: 6px 8px 6px 12px; border-bottom: 1px solid var(--border); }
.partial { flex: none; display: flex; align-items: center; gap: 8px; padding: 6px 12px; font-size: 12.5px; color: var(--warning); background: rgba(194, 124, 14, .06); border-bottom: 1px solid var(--border); }
.raw { flex: 1; min-height: 0; overflow: auto; margin: 0; padding: 10px 12px; font-family: var(--font-mono); font-size: 12.5px; white-space: pre-wrap; word-break: break-all; color: var(--text-2); }
.ta { flex: 1; min-height: 0; border: 0; outline: none; resize: none; padding: 10px 12px; background: var(--bg); color: var(--text); font-family: var(--font-mono); font-size: 12.5px; line-height: 1.6; white-space: pre; }
.tree { flex: 1; min-height: 0; overflow: auto; padding: 4px 0 24px; font-family: var(--font-mono); font-size: 12.5px; }
.row { display: flex; align-items: center; gap: 4px; height: 26px; padding-right: 8px; white-space: nowrap; }
.row:hover { background: var(--bg-hover); }
.tw { width: 16px; height: 16px; display: inline-flex; align-items: center; justify-content: center; border: 0; background: none; padding: 0; color: var(--text-3); flex: none; }
.k { color: var(--cm-ident); cursor: text; }
.k.idx { color: var(--text-3); }
.k.ro { cursor: default; }
.colon { color: var(--text-3); margin-right: 4px; }
.v { cursor: text; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
.v.string { color: var(--cm-str); }
.v.number { color: var(--cm-num); }
.v.null, .v.object, .v.array { color: var(--text-3); cursor: default; }
.ed { height: 22px; min-width: 160px; flex: 0 1 360px; border: 1px solid var(--accent); border-radius: 4px; padding: 0 6px; font-family: var(--font-mono); font-size: 12.5px; background: var(--bg-elev); color: var(--text); outline: none; }
.ed.key { min-width: 100px; flex-basis: 180px; }
.bool, .kind { height: 22px; border: 1px solid var(--border); border-radius: 4px; background: var(--bg); font-size: 11.5px; color: var(--text-2); }
.kind { opacity: 0; }
.row:hover .kind, .kind:focus { opacity: 1; }
.jerr { flex: none; padding: 4px 12px; font-size: 12px; color: var(--danger); border-top: 1px solid var(--border); font-family: var(--font-mono); }
.foot { flex: none; display: flex; align-items: center; gap: 8px; padding: 6px 12px; border-top: 1px solid var(--border); background: var(--bg-soft); }
</style>
