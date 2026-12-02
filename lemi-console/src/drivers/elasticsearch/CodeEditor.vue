<script setup lang="ts">
// 可编辑的 JSON 编辑器（es 语言的高亮，不带补全）：映射、模板定义、整篇文档用。
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { EditorView } from '@codemirror/view'
import { EditorState } from '@codemirror/state'
import { editorBasics } from '@/lib/cm'
import { esLanguage } from './lang'

const model = defineModel<string>({ default: '' })
const props = withDefaults(defineProps<{ readonly?: boolean; height?: string; placeholder?: string }>(), { height: '280px' })
const host = ref<HTMLDivElement>()
let view: EditorView | null = null

onMounted(() => {
  view = new EditorView({
    parent: host.value!,
    state: EditorState.create({
      doc: model.value,
      extensions: [
        editorBasics({ placeholder: props.placeholder }),
        esLanguage,
        EditorView.lineWrapping,
        EditorState.readOnly.of(!!props.readonly),
        EditorView.updateListener.of((u) => { if (u.docChanged) model.value = u.state.doc.toString() }),
      ],
    }),
  })
})
onBeforeUnmount(() => view?.destroy())
watch(model, (v) => {
  if (view && view.state.doc.toString() !== v) view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: v } })
})
</script>

<template>
  <div ref="host" class="ce" :style="{ height }" />
</template>

<style scoped>
.ce { border: 1px solid var(--border-strong); border-radius: var(--radius-m); overflow: hidden; min-height: 0; }
.ce:focus-within { border-color: var(--accent); box-shadow: 0 0 0 2px var(--accent-soft); }
.ce :deep(.cm-editor) { height: 100%; }
</style>
