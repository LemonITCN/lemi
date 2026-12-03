<script setup lang="ts">
// 驱动面板里用的小编辑器（整篇文档、校验规则、集合选项）：CodeMirror + mongo 高亮，v-model 双向同步。
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { EditorView } from '@codemirror/view'
import { EditorState } from '@codemirror/state'
import { editorBasics } from '@/lib/cm'
import { mongoLanguage } from './lang'

const props = withDefaults(defineProps<{ modelValue: string; readonly?: boolean; height?: string; placeholder?: string }>(), { height: '320px' })
const emit = defineEmits<{ 'update:modelValue': [v: string] }>()
const host = ref<HTMLDivElement>()
let view: EditorView | null = null

onMounted(() => {
  view = new EditorView({
    parent: host.value!,
    state: EditorState.create({
      doc: props.modelValue,
      extensions: [
        editorBasics({ placeholder: props.placeholder }),
        mongoLanguage,
        EditorView.lineWrapping,
        EditorState.readOnly.of(!!props.readonly),
        EditorView.updateListener.of((u) => { if (u.docChanged) emit('update:modelValue', u.state.doc.toString()) }),
      ],
    }),
  })
})
watch(() => props.modelValue, (v) => {
  if (view && v !== view.state.doc.toString()) view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: v } })
})
onBeforeUnmount(() => { view?.destroy(); view = null })

defineExpose({
  focus: () => view?.focus(),
  /** 把光标放到第 line 行第 col 列（从 1 开始；错误定位用） */
  goto: (line: number, col: number) => {
    if (!view) return
    const l = view.state.doc.line(Math.min(Math.max(1, line), view.state.doc.lines))
    const pos = Math.min(l.from + Math.max(0, col - 1), l.to)
    view.dispatch({ selection: { anchor: pos }, scrollIntoView: true })
    view.focus()
  },
})
</script>

<template>
  <div ref="host" class="ce" :style="{ height }" />
</template>

<style scoped>
.ce { border: 1px solid var(--border-strong); border-radius: var(--radius-m); overflow: hidden; min-height: 120px; }
.ce :deep(.cm-editor) { height: 100%; }
</style>
