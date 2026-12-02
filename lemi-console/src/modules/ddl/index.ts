// 对象定义（DDL）标签：只读高亮显示表、视图、例程、触发器、事件的创建语句。
import { defineModule } from '@/modules/registry'
import { registerTreeAction } from '@/modules/explorer/actions'
import { useTabs } from '@/stores/tabs'
import type { Conn } from '@/stores/conns'
import { i18n } from '@/i18n'

/** 打开某个对象的 DDL 标签（同一对象只开一个）。catalog 只有 PostgreSQL 用（对象所在的数据库，空为默认库）。 */
export function openDDL(conn: Conn, database: string, kind: string, name: string, catalog = '') {
  const params: Record<string, any> = { connectionId: conn.id, database, kind, name }
  if (catalog) params.catalog = catalog
  const key = catalog ? `ddl:${conn.id}:${catalog}:${database}:${kind}:${name}` : `ddl:${conn.id}:${database}:${kind}:${name}`
  return useTabs().open('ddl', params, { title: `${name} · DDL`, key, connectionId: conn.id })
}

// 对象树右键：表与视图加「查看 DDL」（例程、触发器、事件双击即打开 DDL）
registerTreeAction(['table', 'view'], (ctx, kind) => {
  if (!ctx.database || !ctx.name) return []
  const { conn, database, name } = ctx
  return [{ label: i18n.global.t('ddl.view'), icon: 'code', run: () => openDDL(conn, database, kind, name, ctx.catalog) }]
}, 20)

export default defineModule({
  name: 'ddl',
  tabs: [{ type: 'ddl', component: () => import('./DdlTab.vue'), icon: 'code' }],
})
