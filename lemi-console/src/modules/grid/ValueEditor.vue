<script setup lang="ts">
// 值面板：查看与编辑单个单元格的完整值（长文本、JSON 格式化、二进制十六进制与图片预览）。
// 文档类结果（docMode）：$json 按 JSON 编辑，校验通过后以 {"$json": 值} 提交；特殊类型（$ext）只改文本、类型不变并按类型校验；
// 可以勾选「没有这个字段」（提交 {"$none": true} 删掉字段），在没有的字段上输入即新增该字段。
import { computed, onMounted, ref } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Btn from '@/components/ui/Btn.vue'
import Segmented from '@/components/ui/Segmented.vue'
import type { Cell, ResultColumn } from '@/lib/meta'
import { isExtCell, isJsonCell, isNoneCell, validateExt } from '@/lib/cells'
import { b64ToBytes, bytesToHex, hexToB64, isBin, isDefault, isTrunc, plainText } from './model'
import { copyText } from '@/lib/cm'
import { useToast } from '@/stores/toast'
import { errorText, i18n } from '@/i18n'

const props = defineProps<{ column: ResultColumn; value: Cell | undefined; editable: boolean; loadFull?: () => Promise<Cell>; docMode?: boolean }>()
const emit = defineEmits<{ close: []; save: [Cell] }>()
const toast = useToast()
const t = i18n.global.t

const cur = ref<Cell | undefined>(props.value)
const loading = ref(false)
const binary = computed(() => isBin(cur.value) || props.column.kind === 'binary')
/** 特殊类型（ObjectId、Date…）：编辑时类型不变 */
const extType = computed(() => (isExtCell(cur.value) ? cur.value.$ext : ''))
const mode = ref(binary.value ? 'hex' : isJsonCell(props.value) || props.column.kind === 'json' ? 'json' : 'text')
const text = ref('')
const isNull = ref(cur.value === null || cur.value === undefined)
/** 文档没有这个字段 */
const absent = ref(isNoneCell(cur.value))
const truncated = computed(() => isTrunc(cur.value) || (isBin(cur.value) && b64ToBytes(cur.value.$bin).length < cur.value.len))

function fill() {
  const v = cur.value
  isNull.value = v === null || v === undefined
  absent.value = isNoneCell(v)
  if (isBin(v)) text.value = bytesToHex(b64ToBytes(v.$bin)).toUpperCase().replace(/(..)/g, '$1 ').trim()
  else if (isDefault(v) || isNoneCell(v)) text.value = ''
  else if (isExtCell(v)) text.value = v.v
  else if (isJsonCell(v)) {
    mode.value = 'json'
    text.value = JSON.stringify(v.$json, null, 2) ?? ''
  } else {
    text.value = plainText(v)
    if (mode.value === 'json') pretty()
  }
}

function pretty() {
  try { text.value = JSON.stringify(JSON.parse(text.value), null, 2) } catch {}
}

async function loadAll() {
  if (!props.loadFull) return
  loading.value = true
  try {
    cur.value = await props.loadFull()
    fill()
  } catch (e) {
    toast.error(errorText(e))
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  fill()
  if (truncated.value) loadAll()
})

const image = computed(() => {
  const v = cur.value
  if (!isBin(v)) return ''
  const b = b64ToBytes(v.$bin)
  const sig = bytesToHex(b, 12)
  const mime = sig.startsWith('89504e47') ? 'image/png' : sig.startsWith('ffd8ff') ? 'image/jpeg' : sig.startsWith('47494638') ? 'image/gif' : sig.startsWith('52494646') && sig.slice(16, 24) === '57454250' ? 'image/webp' : ''
  return mime ? `data:${mime};base64,${v.$bin}` : ''
})

const jsonError = computed(() => {
  if (mode.value !== 'json' || isNull.value || absent.value || extType.value || !text.value.trim()) return ''
  try { JSON.parse(text.value); return '' } catch (e: any) { return e.message }
})

const extError = computed(() => {
  if (!extType.value || isNull.value || absent.value) return ''
  const err = validateExt(extType.value, text.value)
  return err ? t('grid.extErr.' + err, { type: extType.value }) : ''
})

function onInput() {
  // 在没有的字段上输入即新增该字段
  if (absent.value) absent.value = false
}

function save() {
  if (props.docMode && absent.value) return emit('save', { $none: true })
  if (isNull.value) return emit('save', null)
  if (binary.value) {
    const hex = text.value.replace(/\s+/g, '')
    if (!/^([0-9a-fA-F]{2})*$/.test(hex)) return toast.error(t('grid.badHex'))
    return emit('save', { $bin: hexToB64(hex), len: hex.length / 2 })
  }
  if (extType.value) {
    if (extError.value) return toast.error(extError.value)
    return emit('save', { $ext: extType.value, v: text.value.trim() })
  }
  if (props.docMode && mode.value === 'json') {
    try { return emit('save', { $json: JSON.parse(text.value) }) } catch { return toast.error(t('grid.badJson')) }
  }
  if (mode.value === 'json' && !jsonError.value && text.value.trim()) {
    try { return emit('save', JSON.stringify(JSON.parse(text.value))) } catch {}
  }
  emit('save', text.value)
}

async function copy() { if (await copyText(text.value)) toast.success(t('common.copied')) }
const modes = computed(() => binary.value ? [{ value: 'hex', label: 'HEX' }] : [{ value: 'text', label: t('grid.text') }, { value: 'json', label: 'JSON' }])
</script>

<template>
  <Modal :open="true" :title="`${column.name} · ${column.type.toLowerCase()}`" :width="640" @update:open="(v: boolean) => !v && emit('close')">
    <div class="ve">
      <div class="bar">
        <span v-if="extType" class="lm-badge accent">{{ extType }}</span>
        <Segmented v-else v-model="mode" :options="modes" @update:model-value="mode === 'json' && pretty()" />
        <span class="lm-spacer" />
        <span v-if="truncated && !loading" class="lm-badge warning">{{ $t('grid.truncated') }}</span>
        <span v-if="loading" class="lm-faint small">{{ $t('common.loading') }}</span>
        <label v-if="docMode && editable" class="nullck"><input v-model="absent" type="checkbox" /> {{ $t('grid.noField') }}</label>
        <label v-if="editable && column.nullable !== false" class="nullck"><input v-model="isNull" type="checkbox" /> NULL</label>
      </div>
      <img v-if="image" :src="image" class="img" alt="" />
      <p v-if="docMode && absent && !editable" class="lm-faint small">{{ $t('grid.noFieldHint') }}</p>
      <textarea v-model="text" class="lm-textarea ta" :class="{ mono: true, dim: isNull || absent }" :readonly="!editable || isNull" spellcheck="false" :rows="extType ? 3 : 14"
        :placeholder="extType === 'Date' ? '2024-05-01T08:00:00Z' : ''" @input="onInput" />
      <p v-if="jsonError" class="err">{{ jsonError }}</p>
      <p v-if="extError && editable" class="err">{{ extError }}</p>
    </div>
    <template #footer>
      <Btn icon="copy" variant="ghost" @click="copy">{{ $t('common.copy') }}</Btn>
      <span class="lm-spacer" />
      <Btn @click="emit('close')">{{ editable ? $t('common.cancel') : $t('common.close') }}</Btn>
      <Btn v-if="editable" variant="primary" :disabled="loading || (truncated && !!loadFull)" @click="save">{{ $t('common.apply') }}</Btn>
    </template>
  </Modal>
</template>

<style scoped>
.ve { display: flex; flex-direction: column; gap: 10px; }
.bar { display: flex; align-items: center; gap: 10px; }
.small { font-size: 12px; margin: 0; }
.nullck { display: flex; align-items: center; gap: 4px; font-size: 12.5px; font-family: var(--font-mono); }
.ta { font-family: var(--font-mono); font-size: 12.5px; min-height: 260px; }
.ta[rows="3"] { min-height: 72px; }
.ta.dim { opacity: .5; }
.img { max-width: 100%; max-height: 240px; object-fit: contain; border-radius: 6px; background: var(--bg-soft); align-self: flex-start; }
.err { margin: 0; color: var(--danger); font-size: 12px; }
</style>
