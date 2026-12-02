<script setup lang="ts">
// 可折叠的 JSON 树：根的下一层直接列出（对象的字段、数组的元素），折叠的对象与数组带一行预览；
// Extended JSON 的单键对象（{"$oid": …}、{"$date": …}）写成 ObjectId("…") 这样的简写。展开状态按路径记住。
import { computed, ref, watch } from 'vue'
import Icon from '@/components/icons/Icon.vue'
import { extLabel } from '@/lib/cells'
import { i18n } from '@/i18n'
import '@/lib/cm/cm.css'

const props = withDefaults(defineProps<{ value: unknown; expandDepth?: number }>(), { expandDepth: 1 })
const t = i18n.global.t
const PAGE = 200

type Kind = 'object' | 'array' | 'string' | 'number' | 'boolean' | 'null' | 'ext'
interface Line { path: string; depth: number; key: string; index: boolean; kind: Kind; text: string; size?: number; open?: boolean; preview?: string; more?: number }

const toggled = ref(new Set<string>())
const limits = ref(new Map<string, number>())
watch(() => props.value, () => { toggled.value = new Set(); limits.value = new Map() })

function kindOf(v: unknown): Kind {
  if (v === null || v === undefined) return 'null'
  if (Array.isArray(v)) return 'array'
  if (typeof v === 'object') return extLabel(v) !== undefined ? 'ext' : 'object'
  if (typeof v === 'string') return 'string'
  if (typeof v === 'number' || typeof v === 'bigint') return 'number'
  if (typeof v === 'boolean') return 'boolean'
  return 'string'
}

function scalar(v: unknown, max = 300): string {
  const k = kindOf(v)
  if (k === 'null') return 'null'
  if (k === 'ext') return extLabel(v)!
  if (k === 'string') {
    const s = JSON.stringify(v)
    return s.length > max ? s.slice(0, max) + '…"' : s
  }
  return String(v)
}

/** 折叠时的一行预览：{ a: 1, b: "x", … } / [1, 2, …]。 */
function preview(v: unknown, max = 110): string {
  const parts: string[] = []
  let len = 0
  const add = (s: string) => { parts.push(s); len += s.length + 2; return len < max }
  if (Array.isArray(v)) {
    for (const x of v) if (!add(kindOf(x) === 'object' ? '{…}' : kindOf(x) === 'array' ? '[…]' : scalar(x, 40))) break
    return '[' + parts.join(', ') + (parts.length < v.length ? ', …' : '') + ']'
  }
  const entries = Object.entries(v as Record<string, unknown>)
  for (const [k, x] of entries) if (!add(`${k}: ${kindOf(x) === 'object' ? '{…}' : kindOf(x) === 'array' ? '[…]' : scalar(x, 40)}`)) break
  return '{ ' + parts.join(', ') + (parts.length < entries.length ? ', …' : '') + ' }'
}

function isOpen(path: string, depth: number) {
  const def = depth < props.expandDepth
  return toggled.value.has(path) ? !def : def
}

const lines = computed<Line[]>(() => {
  const out: Line[] = []
  const walk = (v: unknown, path: string, depth: number) => {
    const entries: [string, unknown, boolean][] = Array.isArray(v) ? v.map((x, i) => [String(i), x, true]) : Object.entries(v as object).map(([k, x]) => [k, x, false])
    const limit = limits.value.get(path) ?? PAGE
    entries.slice(0, limit).forEach(([k, x, index]) => {
      const p = path + '/' + k.replace(/~/g, '~0').replace(/\//g, '~1')
      const kind = kindOf(x)
      if (kind === 'object' || kind === 'array') {
        const size = Array.isArray(x) ? x.length : Object.keys(x as object).length
        const open = size > 0 && isOpen(p, depth)
        out.push({ path: p, depth, key: k, index, kind, text: '', size, open, preview: open ? '' : preview(x) })
        if (open) walk(x, p, depth + 1)
      } else {
        out.push({ path: p, depth, key: k, index, kind, text: scalar(x) })
      }
    })
    if (entries.length > limit) out.push({ path: path + '#more', depth, key: '', index: false, kind: 'null', text: '', more: entries.length - limit })
  }
  const k = kindOf(props.value)
  if (k === 'object' || k === 'array') walk(props.value, '', 0)
  else out.push({ path: '', depth: 0, key: '', index: false, kind: k, text: scalar(props.value, 100000) })
  return out
})

function toggle(l: Line) {
  if (!l.size) return
  const s = new Set(toggled.value)
  if (s.has(l.path)) s.delete(l.path)
  else s.add(l.path)
  toggled.value = s
}

/** 对象与数组的大小标记：{3} / [5] */
function sizeText(l: Line) { return l.kind === 'array' ? '[' + l.size + ']' : '{' + l.size + '}' }

function showMore(l: Line) {
  const path = l.path.slice(0, -'#more'.length)
  const m = new Map(limits.value)
  m.set(path, (m.get(path) ?? PAGE) + PAGE * 5)
  limits.value = m
}
</script>

<template>
  <div class="jt" role="tree">
    <template v-for="l in lines" :key="l.path">
      <div v-if="l.more" class="jl more" :style="{ paddingLeft: 8 + l.depth * 16 + 14 + 'px' }">
        <button type="button" class="link" @click="showMore(l)">{{ t('common.showMore', { n: l.more }) }}</button>
      </div>
      <div v-else class="jl" :class="{ branch: !!l.size }" :style="{ paddingLeft: 8 + l.depth * 16 + 'px' }" role="treeitem" :aria-expanded="l.size ? !!l.open : undefined" @click="toggle(l)">
        <Icon v-if="l.kind === 'object' || l.kind === 'array'" :name="l.open ? 'chevron-down' : 'chevron-right'" :size="12" class="tw" :class="{ hide: !l.size }" />
        <span v-else class="tw-sp" />
        <span v-if="l.key !== '' || l.path !== ''" class="k" :class="{ idx: l.index }">{{ l.key }}</span>
        <template v-if="l.kind === 'object' || l.kind === 'array'">
          <span class="sz">{{ sizeText(l) }}</span>
          <span v-if="!l.open" class="pv lm-ellipsis">{{ l.preview }}</span>
        </template>
        <span v-else class="v" :class="l.kind">{{ l.text }}</span>
      </div>
    </template>
  </div>
</template>

<style scoped>
.jt { font-family: var(--font-mono); font-size: 12.5px; line-height: 22px; padding: 4px 0 12px; min-width: 0; }
.jl { display: flex; align-items: center; gap: 6px; padding-right: 12px; white-space: nowrap; min-width: 0; }
.jl:hover { background: var(--bg-hover); }
.jl.branch { cursor: pointer; }
.tw { color: var(--text-3); flex: none; }
.tw.hide { visibility: hidden; }
.tw-sp { width: 12px; flex: none; }
.k { color: var(--text); flex: none; }
.k::after { content: ':'; color: var(--text-3); }
.k.idx { color: var(--text-3); }
.sz { color: var(--text-3); font-size: 11px; flex: none; }
.pv { color: var(--text-2); min-width: 0; }
.v { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: pre; }
.v.string { color: var(--cm-str); }
.v.number { color: var(--cm-num); }
.v.boolean, .v.null { color: var(--cm-kw); }
.v.ext { color: var(--c-purple); }
.more { line-height: 26px; }
.link { border: 0; background: none; color: var(--accent); padding: 0; font-size: 12px; font-family: var(--font-ui); }
</style>
