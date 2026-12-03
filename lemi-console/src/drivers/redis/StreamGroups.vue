<script setup lang="ts">
// Stream 的消费组侧栏：每个组的待确认数、最后投递的 ID、积压与消费者（key_info.extra.groups，docs/drivers/redis.md §8.1）。
// 可写时可以新建与删除消费组（/data/apply 的 xgroup_create / xgroup_destroy）。
import { ref } from 'vue'
import IconBtn from '@/components/ui/IconBtn.vue'
import Icon from '@/components/icons/Icon.vue'
import { shortDuration, type StreamGroup } from './keyview'

defineProps<{ groups: StreamGroup[]; editable: boolean }>()
const emit = defineEmits<{ create: []; destroy: [name: string] }>()
const open = ref<Record<string, boolean>>({})

const num = (v: unknown) => (v === null || v === undefined || v === '' ? '—' : Number(v).toLocaleString())
const ms = (v: unknown) => (typeof v === 'number' && v >= 0 ? shortDuration(Math.floor(v / 1000)) || '0s' : '—')
</script>

<template>
  <aside class="sg">
    <div class="head">
      <span class="title">{{ $t('redis.groups.title') }}</span>
      <span class="lm-faint n">{{ groups.length }}</span>
      <span class="lm-spacer" />
      <IconBtn v-if="editable" icon="plus" :size="14" :label="$t('redis.groups.create')" @click="emit('create')" />
    </div>
    <div v-if="!groups.length" class="lm-empty small">{{ $t('redis.groups.empty') }}</div>
    <div v-for="g in groups" :key="g.name" class="grp">
      <div class="gh" @click="open[g.name] = !open[g.name]">
        <Icon :name="open[g.name] ? 'chevron-down' : 'chevron-right'" :size="12" class="tw" />
        <span class="gname lm-mono lm-ellipsis" :title="g.name">{{ g.name }}</span>
        <span class="lm-spacer" />
        <IconBtn v-if="editable" icon="trash" :size="13" :label="$t('redis.groups.destroy')" @click.stop="emit('destroy', g.name)" />
      </div>
      <dl class="facts">
        <div><dt>{{ $t('redis.groups.pending') }}</dt><dd>{{ num(g.pending) }}</dd></div>
        <div><dt>{{ $t('redis.groups.consumers') }}</dt><dd>{{ num(g.consumers) }}</dd></div>
        <div><dt>{{ $t('redis.groups.lag') }}</dt><dd>{{ num(g.lag) }}</dd></div>
        <div><dt>{{ $t('redis.groups.entriesRead') }}</dt><dd>{{ num(g.entries_read) }}</dd></div>
        <div class="wide"><dt>{{ $t('redis.groups.lastId') }}</dt><dd class="lm-mono">{{ g.last_delivered_id || '—' }}</dd></div>
      </dl>
      <div v-if="open[g.name]" class="cons">
        <div v-if="!(g.consumer_list || []).length" class="lm-faint small">{{ $t('redis.groups.noConsumers') }}</div>
        <div v-for="c in g.consumer_list || []" :key="c.name" class="con">
          <span class="lm-mono lm-ellipsis cname" :title="c.name">{{ c.name }}</span>
          <span class="lm-faint">{{ $t('redis.groups.pending') }} {{ num(c.pending) }}</span>
          <span class="lm-faint">{{ $t('redis.groups.idle') }} {{ ms(c.idle_ms) }}</span>
        </div>
      </div>
    </div>
  </aside>
</template>

<style scoped>
.sg { width: 260px; flex: none; border-left: 1px solid var(--border); background: var(--bg-soft); overflow: auto; font-size: 12.5px; }
.head { display: flex; align-items: center; gap: 6px; height: 34px; padding: 0 6px 0 12px; border-bottom: 1px solid var(--border); position: sticky; top: 0; background: var(--bg-soft); }
.title { font-weight: 600; }
.n { font-size: 11.5px; }
.small { font-size: 12px; padding: 12px; }
.grp { border-bottom: 1px solid var(--border); padding: 6px 6px 8px 8px; }
.gh { display: flex; align-items: center; gap: 4px; height: 26px; cursor: pointer; }
.tw { color: var(--text-3); flex: none; }
.gname { font-weight: 500; min-width: 0; }
.facts { display: grid; grid-template-columns: 1fr 1fr; gap: 4px 10px; margin: 4px 0 0 16px; }
.facts .wide { grid-column: 1 / -1; }
.facts dt { font-size: 11px; color: var(--text-3); }
.facts dd { margin: 0; font-variant-numeric: tabular-nums; word-break: break-all; }
.cons { margin: 8px 0 0 16px; display: flex; flex-direction: column; gap: 4px; }
.con { display: grid; grid-template-columns: minmax(0, 1fr) auto auto; gap: 8px; font-size: 12px; }
.cname { min-width: 0; }
@media (max-width: 760px) { .sg { width: 100%; border-left: 0; border-top: 1px solid var(--border); max-height: 40%; } }
</style>
