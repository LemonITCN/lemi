<script setup lang="ts">
// 设置 → 数据库工具（实例管理员）：按工具族（MySQL、PostgreSQL、MongoDB）分区，列出清单里的版本与下载状态、下载 / 删除，
// 以及指定服务器上已安装的客户端（GET /admin/dumptools 的 families，docs/spec.md §23.2）。
import { computed, onMounted, ref, watch } from 'vue'
import Btn from '@/components/ui/Btn.vue'
import TextField from '@/components/ui/TextField.vue'
import Segmented from '@/components/ui/Segmented.vue'
import InfoTip from '@/components/ui/InfoTip.vue'
import Icon from '@/components/icons/Icon.vue'
import { api } from '@/api/client'
import { useToast } from '@/stores/toast'
import { withReauth } from '@/lib/reauth'
import { confirmDialog } from '@/lib/confirm'
import { errorText, i18n } from '@/i18n'
import { formatBytes } from './api'
import { familyLabel, toolPaths, type ToolFamily } from './tools'

const toast = useToast()
const t = i18n.global.t
const families = ref<ToolFamily[]>([])
const baseUrl = ref('')
const current = ref('mysql')
/** 正在下载的「族/版本」 */
const installing = ref('')
/** 自定义路径表单：程序名 → 路径 */
const paths = ref<Record<string, string>>({})
const saving = ref(false)

const fam = computed(() => families.value.find((f) => f.id === current.value) || families.value[0])
/** 有词条时返回译文，否则 undefined */
const tr = (k: string) => (i18n.global.te(k) ? t(k) : undefined)
const options = computed(() => families.value.map((f) => ({ value: f.id, label: familyLabel(f, tr) })))
const famHelp = computed(() => tr(`backup.tools.familyHelp.${fam.value?.id}`) || '')

function fillPaths() { paths.value = toolPaths(fam.value) }

/** resetPaths：用已保存的路径重填表单（下载、删除后不重填，免得丢掉正在填的路径） */
async function load(resetPaths = true) {
  try {
    const st = await api.get('/admin/dumptools')
    families.value = st.families || []
    baseUrl.value = st.base_url || ''
    if (!families.value.some((f) => f.id === current.value) && families.value.length) current.value = families.value[0].id
    if (resetPaths) fillPaths()
  } catch (e) { toast.error(errorText(e)) }
}
onMounted(() => load())
watch(current, fillPaths)

const versionPath = (f: string, v: string) => `/admin/dumptools/${encodeURIComponent(f)}/${encodeURIComponent(v)}`

async function install(v: string) {
  const f = fam.value
  if (!f) return
  installing.value = f.id + '/' + v
  try { await api.post(versionPath(f.id, v) + '/install'); await load(false) } catch (e) { toast.error(errorText(e)) } finally { installing.value = '' }
}
async function remove(v: string) {
  const f = fam.value
  if (!f) return
  const name = familyLabel(f, tr)
  if (!(await confirmDialog({ title: t('backup.tools.remove'), message: t('backup.tools.removeConfirmFamily', { name, v }), danger: true, okText: t('common.delete') }))) return
  try { await api.del(versionPath(f.id, v)); await load(false) } catch (e) { toast.error(errorText(e)) }
}
async function saveCustom() {
  const f = fam.value
  if (!f) return
  saving.value = true
  try {
    const body = Object.fromEntries(f.programs.map((p) => [p, (paths.value[p] || '').trim()]))
    await withReauth(() => api.put(`/admin/dumptools/${encodeURIComponent(f.id)}/custom`, body))
    toast.success(t('common.saved'))
    await load()
  } catch (e) { toast.error(errorText(e)) } finally { saving.value = false }
}
</script>

<template>
  <div v-if="fam">
    <div class="lm-section">
      <div class="head">
        <Segmented v-model="current" :options="options" />
        <InfoTip :width="320" :text="$t('backup.tools.introAll')" />
      </div>
      <div class="facts">
        <span><span class="lm-faint">{{ $t('backup.tools.platform') }}</span> <b class="lm-mono">{{ fam.platform || '—' }}</b></span>
        <span class="url"><span class="lm-faint">{{ $t('backup.tools.baseUrl') }}</span> <span class="lm-mono lm-ellipsis">{{ baseUrl }}</span></span>
      </div>
    </div>
    <div class="lm-section">
      <h3>{{ $t('backup.tools.downloads') }}<InfoTip v-if="famHelp" :width="320" :text="famHelp" /></h3>
      <div v-if="fam.platform_error" class="warn"><Icon name="warning" :size="14" />{{ fam.platform_error }}</div>
      <div v-if="!fam.versions.length" class="lm-card lm-empty">{{ $t('backup.tools.none') }}</div>
      <div v-else class="lm-card tbl">
        <table class="lm-table">
          <thead><tr><th>{{ $t('backup.tools.version') }}</th><th>{{ $t('backup.tools.series') }}</th><th>{{ $t('backup.tools.state') }}</th><th>{{ $t('backup.tools.size') }}</th><th /></tr></thead>
          <tbody>
            <tr v-for="v in fam.versions" :key="v.version">
              <td class="lm-mono">{{ v.version }}</td>
              <td>{{ v.series }}</td>
              <td>
                <span v-if="v.installed" class="lm-badge success">{{ v.source === 'preinstalled' ? $t('backup.tools.preinstalled') : $t('backup.tools.installed') }}</span>
                <span v-else-if="v.available" class="lm-badge">{{ $t('backup.tools.available') }}</span>
                <span v-else class="lm-faint">{{ $t('backup.tools.unavailable') }}</span>
              </td>
              <td>{{ v.installed ? formatBytes(v.size_bytes || 0) : '' }}</td>
              <td class="acts">
                <Btn v-if="v.available && !v.installed" size="sm" icon="download" :loading="installing === fam.id + '/' + v.version" :disabled="!!installing && installing !== fam.id + '/' + v.version" @click="install(v.version)">{{ installing === fam.id + '/' + v.version ? $t('backup.tools.installing') : $t('backup.tools.install') }}</Btn>
                <Btn v-if="v.installed && v.source !== 'preinstalled'" size="sm" variant="ghost" @click="remove(v.version)">{{ $t('backup.tools.remove') }}</Btn>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>
    <div class="lm-section">
      <h3>{{ $t('backup.tools.custom') }}<InfoTip :width="320" :text="$t('backup.tools.customHelpFamily', { programs: fam.programs.join(' / ') })" /></h3>
      <div class="lm-form">
        <TextField v-for="p in fam.programs" :key="fam.id + '/' + p" v-model="paths[p]" mono :label="$t('backup.tools.path', { p })" :placeholder="'/usr/bin/' + p" />
      </div>
      <div v-if="fam.custom_version" class="ok"><Icon name="success" :size="14" />{{ $t('backup.tools.customVersion', { v: fam.custom_version }) }}</div>
      <div v-if="fam.custom_error" class="warn"><Icon name="warning" :size="14" />{{ $t('backup.tools.customError', { e: fam.custom_error }) }}</div>
      <Btn class="save" variant="primary" :loading="saving" @click="saveCustom">{{ $t('common.save') }}</Btn>
    </div>
  </div>
</template>

<style scoped>
.head { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 12px; }
.lm-section > h3 { display: flex; align-items: center; gap: 4px; }
.facts { display: flex; flex-wrap: wrap; gap: 6px 20px; font-size: 12.5px; }
.facts .url { display: flex; gap: 6px; min-width: 0; max-width: 100%; }
.tbl { overflow-x: auto; }
.acts { text-align: right; white-space: nowrap; }
.warn, .ok { display: flex; align-items: center; gap: 6px; font-size: 12.5px; margin: 10px 0; }
.warn { color: var(--warning); }
.ok { color: var(--success); }
.save { margin-top: 14px; }
</style>
