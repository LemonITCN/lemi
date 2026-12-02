// 表结构设计器标签：新建表 / 修改表结构，执行前预览生成的 DDL。
import { defineModule } from '@/modules/registry'
import { registerTreeAction } from '@/modules/explorer/actions'
import { useTabs } from '@/stores/tabs'
import type { Conn } from '@/stores/conns'
import { hasCap } from '@/lib/dialect'
import { i18n } from '@/i18n'

/** 打开设计器；不给 table 为新建表。catalog 只有 PostgreSQL 用（表所在的数据库，空为默认库）。 */
export function openDesigner(conn: Conn, database: string, table?: string, catalog = '') {
  const t = i18n.global.t
  const extra: Record<string, any> = catalog ? { catalog } : {}
  if (table) {
    const key = catalog ? `designer:${conn.id}:${catalog}:${database}:${table}` : `designer:${conn.id}:${database}:${table}`
    return useTabs().open('designer', { connectionId: conn.id, database, table, ...extra }, { title: `${table} · ${t('designer.design')}`, key, connectionId: conn.id })
  }
  return useTabs().open('designer', { connectionId: conn.id, database, ...extra }, { title: t('designer.newTable'), connectionId: conn.id })
}

registerTreeAction(['database', 'table'], (ctx, kind) => {
  const { conn, database } = ctx
  if (!database || !hasCap(conn, 'ddl')) return []
  const t = i18n.global.t
  if (kind === 'database') return [{ label: t('designer.newTable'), icon: 'plus', run: () => openDesigner(conn, database, undefined, ctx.catalog) }]
  if (!ctx.name) return []
  const name = ctx.name
  return [{ label: t('designer.design'), icon: 'columns', run: () => openDesigner(conn, database, name, ctx.catalog) }]
}, 30)

export default defineModule({
  name: 'designer',
  tabs: [{ type: 'designer', component: () => import('./DesignerTab.vue'), icon: 'columns' }],
})
