<script setup lang="ts">
// 只读代码视图（高亮、可选中复制）。DDL 标签、提交前 SQL 预览、设计器预览共用。
// lang 为查询语言（query_language，见 src/drivers）时按该语言显示，非 SQL 语言（mongo、redis、es）的命令预览用它。
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { EditorView } from '@codemirror/view'
import { createReadonlyView, setDoc } from '@/lib/cm'
import { languageFor } from '@/drivers'
import type { Dialect } from '@/lib/sql'

const props = withDefaults(defineProps<{ code: string; dialect?: Dialect; lang?: string; lineNumbers?: boolean; wrap?: boolean; maxHeight?: string; fill?: boolean }>(), { dialect: 'mysql', lineNumbers: true, wrap: true })
const host = ref<HTMLDivElement>()
let view: EditorView | null = null

onMounted(() => {
  view = createReadonlyView(host.value!, props.code, props.dialect, { lineNumbers: props.lineNumbers, wrap: props.wrap, language: props.lang ? languageFor(props.lang).extension() : undefined })
})
onBeforeUnmount(() => view?.destroy())
watch(() => props.code, (c) => { if (view && view.state.doc.toString() !== c) setDoc(view, c) })
</script>

<template>
  <div ref="host" class="sqlview" :class="{ fill }" :style="maxHeight ? { maxHeight } : undefined" />
</template>

<style scoped>
.sqlview { border: 1px solid var(--border); border-radius: var(--radius-m); overflow: auto; min-height: 0; }
.sqlview.fill { border: 0; border-radius: 0; height: 100%; }
.sqlview :deep(.cm-editor) { height: auto; min-height: 100%; }
.sqlview.fill :deep(.cm-editor) { height: 100%; }
</style>
