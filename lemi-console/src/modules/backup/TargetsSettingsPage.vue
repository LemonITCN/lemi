<script setup lang="ts">
// 设置 → 存储目标：与备份页「存储目标」是同一份数据（空间级，所有备份计划都可选用）。查看要空间成员，修改要空间管理员。
import { onMounted, ref, watch } from 'vue'
import Btn from '@/components/ui/Btn.vue'
import TargetsPane from './TargetsPane.vue'
import TargetEditor from './TargetEditor.vue'
import { api } from '@/api/client'
import { useSession } from '@/stores/session'
import { useToast } from '@/stores/toast'
import { errorText } from '@/i18n'
import type { Plan, Target, TargetKind } from './api'

const session = useSession()
const toast = useToast()
const targets = ref<Target[]>([])
const kinds = ref<TargetKind[]>([])
const plans = ref<Plan[]>([])
const loaded = ref(false)
const editing = ref<Target | null>(null)
const editorOpen = ref(false)

async function load() {
  const ws = session.current?.id
  if (!ws) return
  try {
    const [tg, k, p] = await Promise.all([
      api.get(`/workspaces/${ws}/backups/targets`),
      kinds.value.length ? Promise.resolve({ kinds: kinds.value }) : api.get(`/workspaces/${ws}/backups/kinds`),
      api.get(`/workspaces/${ws}/backups/plans`),
    ])
    targets.value = tg.targets || []
    kinds.value = k.kinds || []
    plans.value = p.plans || []
  } catch (e) { toast.error(errorText(e)) } finally { loaded.value = true }
}
onMounted(load)
watch(() => session.current?.id, load)

function openEditor(tg: Target | null) {
  editing.value = tg
  editorOpen.value = true
}
</script>

<template>
  <div>
    <div class="h">
      <p class="desc">{{ $t('backup.targets.settingsIntro') }}</p>
      <Btn v-if="session.atLeast('admin') && targets.length" size="sm" variant="primary" icon="plus" class="nb" @click="openEditor(null)">{{ $t('backup.targets.new') }}</Btn>
    </div>
    <TargetsPane :targets="targets" :kinds="kinds" :plans="plans" :loaded="loaded" @edit="openEditor" @changed="load" />
    <TargetEditor v-model:open="editorOpen" :target="editing" :kinds="kinds" @saved="load" />
  </div>
</template>

<style scoped>
.h { display: flex; align-items: flex-start; gap: 16px; margin-bottom: 4px; }
.desc { margin: 0 0 12px; color: var(--text-2); font-size: 13px; flex: 1; line-height: 1.6; }
.nb { flex: none; }
</style>
