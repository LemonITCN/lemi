<script setup lang="ts">
// PostgreSQL 表结构设计器「表选项」里的检查约束：名称 + 表达式（可写成 price > 0 或 CHECK (price > 0)）。
// 从父表继承来的只读显示；提交时后端按名称比较，删掉的约束 DROP、改过的先删后加。
import IconBtn from '@/components/ui/IconBtn.vue'
import Btn from '@/components/ui/Btn.vue'
import { newCheck, type CheckDraft } from '@/modules/designer/design'

const props = defineProps<{ checks: CheckDraft[] }>()

function add() { props.checks.push(newCheck()) }
function remove(i: number) { props.checks.splice(i, 1) }
</script>

<template>
  <div class="checks">
    <div class="head">
      <span class="lm-label">{{ $t('postgres.designer.checks') }}</span>
      <span class="lm-spacer" />
      <Btn size="sm" variant="ghost" icon="plus" @click="add">{{ $t('postgres.designer.addCheck') }}</Btn>
    </div>
    <div v-if="!checks.length" class="lm-faint empty">{{ $t('postgres.designer.noChecks') }}</div>
    <div v-for="(c, i) in checks" :key="c.key" class="row" :class="{ locked: c.inherited }">
      <input v-model="c.name" class="ci name mono" :disabled="c.inherited" :placeholder="$t('postgres.designer.checkName')" spellcheck="false" />
      <input v-model="c.expr" class="ci expr mono" :disabled="c.inherited" placeholder="price > 0" spellcheck="false" />
      <span v-if="c.inherited" class="lm-badge">{{ $t('postgres.designer.inherited') }}</span>
      <span v-else-if="c.not_valid" class="lm-badge warning">NOT VALID</span>
      <IconBtn icon="trash" :size="15" :label="$t('common.delete')" :disabled="c.inherited" @click="remove(i)" />
    </div>
  </div>
</template>

<style scoped>
.checks { display: flex; flex-direction: column; gap: 6px; margin-top: 16px; }
.head { display: flex; align-items: center; }
.empty { font-size: 13px; }
.row { display: flex; align-items: center; gap: 6px; min-width: 0; }
.row.locked { opacity: .7; }
.ci { height: 32px; padding: 0 8px; border-radius: var(--radius-m); border: 1px solid var(--border-strong); background: var(--bg); outline: none; min-width: 0; }
.ci:focus { border-color: var(--accent); box-shadow: 0 0 0 3px var(--accent-soft); }
.mono { font-family: var(--font-mono); font-size: 13px; }
.name { width: 200px; flex: none; }
.expr { flex: 1; }
@media (max-width: 760px) { .row { flex-wrap: wrap; } .name { width: 100%; } }
</style>
