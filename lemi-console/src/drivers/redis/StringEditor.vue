<script setup lang="ts">
// 字符串值编辑器：文本 / JSON / 十六进制 / 图片。值超过单元格上限时先只有前 64 KB，「加载完整值」取完整值（上限 16 MB）后才能保存。
// 合法 UTF-8 的值按文本编辑，二进制值按十六进制编辑；保存时文本写成字符串，十六进制写成 $bin。
import { computed, ref, watch } from 'vue'
import Btn from '@/components/ui/Btn.vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Segmented from '@/components/ui/Segmented.vue'
import Icon from '@/components/icons/Icon.vue'
import JsonView from '@/components/json/JsonView.vue'
import type { Cell } from '@/lib/meta'
import { formatBytes } from '@/lib/meta'
import { copyText } from '@/lib/clipboard'
import { useToast } from '@/stores/toast'
import { errorText, i18n } from '@/i18n'
import { bytesToB64, cellBytes, decodeUtf8, fullLength, hexText, imageMime, isPartial, looksLikeJSON, parseHexText } from './keyview'

const props = defineProps<{ value: Cell | undefined; editable: boolean; loadFull: () => Promise<Cell>; saving?: boolean }>()
const emit = defineEmits<{ save: [value: Cell, old: Cell | undefined]; dirty: [boolean] }>()
const toast = useToast()
const t = i18n.global.t

/** 当前编辑的基准值（加载完整值后替换） */
const base = ref<Cell | undefined>(props.value)
const loading = ref(false)
const mode = ref('text')
const draft = ref('')
const wrap = ref(true)

const bytes = computed(() => cellBytes(base.value) || new Uint8Array())
/** 不是合法 UTF-8（只能按十六进制编辑） */
const binary = computed(() => typeof base.value === 'object' && base.value !== null && '$bin' in base.value && decodeUtf8(bytes.value) === null)
const partial = computed(() => isPartial(base.value))
const total = computed(() => fullLength(base.value))
const mime = computed(() => imageMime(bytes.value))
const imgSrc = computed(() => (mime.value && !partial.value ? `data:${mime.value};base64,${bytesToB64(bytes.value)}` : ''))

const modes = computed(() => {
  const list = binary.value ? [] : [{ value: 'text', label: t('redis.string.text') }, { value: 'json', label: 'JSON' }]
  list.push({ value: 'hex', label: t('redis.string.hex') })
  if (mime.value) list.push({ value: 'image', label: t('redis.string.image') })
  return list
})

/** 编辑框的原始内容（按当前模式），用来判断有没有改动 */
function textFor(m: string): string {
  if (m === 'hex') return hexText(bytes.value)
  if (binary.value) return ''
  return decodeUtf8(bytes.value) ?? ''
}
const original = computed(() => textFor(mode.value))
const dirty = computed(() => mode.value !== 'image' && draft.value !== original.value)
watch(dirty, (d) => emit('dirty', d))

function reset(keepMode = false) {
  if (!keepMode) mode.value = mime.value ? 'image' : binary.value ? 'hex' : looksLikeJSON(textFor('text')) ? 'json' : 'text'
  draft.value = textFor(mode.value)
}

watch(() => props.value, (v) => { base.value = v; reset() }, { immediate: true })

function switchMode(m: string) {
  // 模式之间的内容互相换算：文本 ↔ 十六进制按 UTF-8；有改动时先换算改动后的内容
  if (m === mode.value) return
  if (dirty.value) {
    const cur = draftBytes()
    if (!cur) { toast.error(t('redis.string.badHex')); return }
    mode.value = m
    if (m === 'hex') draft.value = hexText(cur)
    else if (m === 'text' || m === 'json') {
      const s = decodeUtf8(cur)
      if (s === null) { toast.error(t('redis.string.notText')); mode.value = 'hex'; return }
      draft.value = s
    }
    return
  }
  mode.value = m
  draft.value = textFor(m)
}

/** 编辑框内容对应的字节（十六进制不合法时返回 null） */
function draftBytes(): Uint8Array | null {
  if (mode.value === 'hex') return parseHexText(draft.value)
  return new TextEncoder().encode(draft.value)
}

const jsonError = computed(() => {
  if (mode.value !== 'json' || !draft.value.trim()) return ''
  try { JSON.parse(draft.value); return '' } catch (e: any) { return e.message }
})
const jsonValue = computed(() => {
  if (mode.value !== 'json' || jsonError.value || !draft.value.trim()) return undefined
  try { return JSON.parse(draft.value) } catch { return undefined }
})
const showTree = ref(false)

function format(pretty: boolean) {
  try { draft.value = JSON.stringify(JSON.parse(draft.value), null, pretty ? 2 : undefined) } catch (e: any) { toast.error(t('redis.string.badJson', { err: e.message })) }
}

async function loadAll() {
  loading.value = true
  try {
    base.value = await props.loadFull()
    reset(true)
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    loading.value = false
  }
}

function save() {
  if (partial.value || !dirty.value) return
  if (mode.value === 'json' && jsonError.value) { toast.error(t('redis.string.badJson', { err: jsonError.value })); return }
  const b = draftBytes()
  if (!b) { toast.error(t('redis.string.badHex')); return }
  // 文本模式写字符串；十六进制写 $bin（服务端按字节写入）
  const v: Cell = mode.value === 'hex' ? { $bin: bytesToB64(b), len: b.length } : draft.value
  emit('save', v, partial.value ? undefined : base.value)
}

async function copy() {
  if (await copyText(mode.value === 'image' ? textFor('hex') : draft.value)) toast.success(t('common.copied'))
}

function onKey(e: KeyboardEvent) {
  if ((e.metaKey || e.ctrlKey) && e.key === 's') { e.preventDefault(); save() }
}
</script>

<template>
  <div class="se">
    <div class="bar">
      <Segmented :model-value="mode" :options="modes" @update:model-value="switchMode" />
      <template v-if="mode === 'json'">
        <IconBtn icon="format" :size="15" :label="$t('redis.string.format')" :disabled="!!jsonError || !draft.trim()" @click="format(true)" />
        <IconBtn icon="collapse" :size="15" :label="$t('redis.string.minify')" :disabled="!!jsonError || !draft.trim()" @click="format(false)" />
        <IconBtn icon="list" :size="15" :label="$t('redis.string.tree')" :active="showTree" :disabled="jsonValue === undefined" @click="showTree = !showTree" />
      </template>
      <IconBtn v-if="mode === 'text' || mode === 'json'" icon="wrap" :size="15" :label="$t('redis.string.wrap')" :active="wrap" @click="wrap = !wrap" />
      <span class="lm-spacer" />
      <span class="lm-faint meta">{{ $t('redis.string.bytes', { n: total.toLocaleString() }) }}<template v-if="binary"> · {{ $t('redis.string.binary') }}</template></span>
      <IconBtn icon="copy" :size="15" :label="$t('common.copy')" @click="copy" />
    </div>
    <div v-if="partial" class="partial">
      <Icon name="warning" :size="14" />
      <span>{{ $t('redis.string.partial', { n: formatBytes(bytes.length), total: formatBytes(total) }) }}</span>
      <Btn size="sm" :loading="loading" @click="loadAll">{{ $t('redis.string.loadFull') }}</Btn>
    </div>
    <div class="area">
      <div v-if="mode === 'image'" class="img"><img v-if="imgSrc" :src="imgSrc" alt="" /><span v-else class="lm-faint">{{ $t('redis.string.loadToPreview') }}</span></div>
      <div v-else-if="mode === 'json' && showTree && jsonValue !== undefined" class="tree"><JsonView :value="jsonValue" :expand-depth="2" /></div>
      <textarea v-else v-model="draft" class="ta" :class="{ nowrap: !wrap || mode === 'hex' }" :readonly="!editable || partial" spellcheck="false" @keydown="onKey" />
    </div>
    <div v-if="jsonError && mode === 'json'" class="jerr">{{ jsonError }}</div>
    <div v-if="editable" class="foot">
      <Btn size="sm" variant="ghost" icon="undo" :disabled="!dirty" @click="reset(true)">{{ $t('redis.string.revert') }}</Btn>
      <span class="lm-spacer" />
      <Btn size="sm" variant="primary" icon="check" :disabled="!dirty || partial || (mode === 'json' && !!jsonError)" :loading="saving" @click="save">{{ $t('redis.string.save') }}</Btn>
    </div>
  </div>
</template>

<style scoped>
.se { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.bar { flex: none; display: flex; align-items: center; gap: 4px; padding: 6px 8px 6px 12px; border-bottom: 1px solid var(--border); }
.meta { font-size: 12px; margin-right: 4px; white-space: nowrap; }
.partial { flex: none; display: flex; align-items: center; gap: 8px; padding: 6px 12px; font-size: 12.5px; color: var(--warning); background: rgba(194, 124, 14, .06); border-bottom: 1px solid var(--border); }
.area { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.ta { flex: 1; min-height: 0; border: 0; outline: none; resize: none; padding: 10px 12px; background: var(--bg); color: var(--text); font-family: var(--font-mono); font-size: 12.5px; line-height: 1.6; white-space: pre-wrap; word-break: break-all; }
.ta.nowrap { white-space: pre; overflow: auto; word-break: normal; }
.ta[readonly] { color: var(--text-2); }
.img { flex: 1; min-height: 0; overflow: auto; display: flex; align-items: flex-start; justify-content: center; padding: 16px; background: var(--bg-soft); }
.img img { max-width: 100%; object-fit: contain; border-radius: 6px; background: repeating-conic-gradient(var(--bg-sunken) 0 25%, var(--bg) 0 50%) 0 0 / 16px 16px; }
.tree { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.jerr { flex: none; padding: 4px 12px; font-size: 12px; color: var(--danger); border-top: 1px solid var(--border); font-family: var(--font-mono); }
.foot { flex: none; display: flex; align-items: center; gap: 8px; padding: 6px 12px; border-top: 1px solid var(--border); background: var(--bg-soft); }
</style>
