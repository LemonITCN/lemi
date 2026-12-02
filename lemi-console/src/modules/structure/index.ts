// 非关系库对象的结构标签（只读）：集合 / 索引 / 键的字段类型分布、索引、校验规则、映射、设置与统计
// （GET /databases/{db}/tables/{name} 返回的 CollectionInfo，docs/drivers.md §7）。关系库用设计器与 DDL 标签。
import { defineModule } from '@/modules/registry'
import { useTabs } from '@/stores/tabs'
import type { Conn } from '@/stores/conns'
import { i18n } from '@/i18n'

/** 打开对象的结构标签（同一对象只开一个）；section 为定位到的分区（fields | indexes | validator | mapping | settings）。 */
export function openStructure(conn: Conn, o: { database: string; name: string; catalog?: string; section?: string }) {
  const params: Record<string, any> = { connectionId: conn.id, database: o.database, name: o.name }
  if (o.catalog) params.catalog = o.catalog
  if (o.section) params.section = o.section
  const key = `structure:${conn.id}:${o.catalog || ''}:${o.database}:${o.name}`
  return useTabs().open('structure', params, { title: `${o.name} · ${i18n.global.t('structure.title')}`, key, connectionId: conn.id })
}

export default defineModule({
  name: 'structure',
  tabs: [{ type: 'structure', component: () => import('./StructureTab.vue'), icon: 'columns' }],
})
