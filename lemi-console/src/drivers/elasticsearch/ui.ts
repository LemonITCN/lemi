// Elasticsearch 驱动的界面扩展（registerDriverUI）：结构页、新建索引与模板、索引节点的额外菜单（打开 / 关闭、刷新、强制合并、
// 清缓存、重建、添加别名、滚动）、表格与控制台结果的「编辑文档（JSON）」。全部走 POST /designer 或 /actions 先预览后执行。
import type { MenuItem } from '@/components/ui/Menu.vue'
import type { Conn } from '@/stores/conns'
import type { NavNode } from '@/lib/nav'
import type { Cell } from '@/lib/meta'
import { isNoneCell } from '@/lib/cells'
import { openDialog } from '@/lib/dialogs'
import { i18n } from '@/i18n'
import { registerDriverUI, type DriverNodeContext, type DriverRowContext } from '../registry'
import type { FormSpec } from './ActionFormDialog.vue'

const t = (k: string, p?: Record<string, unknown>) => i18n.global.t(k, p || {}) as string

/** 预览并执行一个 /designer 或 /actions 请求；返回执行响应（取消或失败为 undefined）。 */
export async function openPlan(o: { conn: Conn; title: string; path: '/designer' | '/actions'; body: Record<string, unknown>; danger?: boolean; confirmName?: string }) {
  const comp = (await import('./PlanDialog.vue')).default
  const r = await openDialog<any>(comp, o)
  return r && (r.failed_at ?? -1) < 0 ? r : undefined
}

/** 对象（索引、别名、数据流）上的驱动动作：有参数时先填表单，再预览执行。 */
export async function runEsAction(conn: Conn, o: { db?: string; table: string; name?: string }, action: string, fields: FormSpec[] = []) {
  let params: Record<string, unknown> | undefined = {}
  const title = t('es.act.' + action, { name: o.name || o.table })
  if (fields.length) {
    const comp = (await import('./ActionFormDialog.vue')).default
    params = await openDialog<Record<string, unknown>>(comp, { title, fields })
    if (!params) return undefined
  }
  // 关闭索引后不能读写：执行按钮按危险操作显示
  return openPlan({ conn, title, path: '/actions', body: { action, db: o.db || '_', table: o.table, params }, danger: action === 'es_close' })
}

export const reindexFields = (): FormSpec[] => [
  { key: 'dest', label: t('es.field.dest'), type: 'text', required: true },
  { key: 'query', label: t('es.field.query'), type: 'json', placeholder: '{"match_all": {}}' },
  { key: 'op_type', label: t('es.field.op_type'), type: 'select', value: 'index', options: [{ value: 'index', label: t('es.field.opIndex') }, { value: 'create', label: t('es.field.opCreate') }] },
]
export const aliasFields = (): FormSpec[] => [
  { key: 'name', label: t('es.field.name'), type: 'text', required: true },
  { key: 'body', label: t('es.field.body'), type: 'json', placeholder: '{"filter": {"term": {"status": "active"}}, "is_write_index": false}' },
]
export const forcemergeFields = (): FormSpec[] => [{ key: 'max_num_segments', label: t('es.field.max_num_segments'), type: 'number', placeholder: '1' }]

/** 新建索引对话框；成功返回 true。 */
export async function openCreateIndex(conn: Conn) {
  const comp = (await import('./CreateIndexDialog.vue')).default
  return openDialog<boolean>(comp, { conn })
}

/** 新建或编辑模板；name 为空是新建。 */
export async function openTemplate(conn: Conn, o: { kind?: string; name?: string; table?: string; template?: unknown } = {}) {
  const comp = (await import('./TemplateDialog.vue')).default
  return openDialog<boolean>(comp, { conn, ...o })
}

/** 整篇文档编辑器；保存成功返回 true。 */
export async function openDocEditor(o: { conn: Conn; db: string; table: string; catalog?: string; key: Record<string, string>; editable: boolean }) {
  const comp = (await import('./DocEditor.vue')).default
  return openDialog<boolean>(comp, o)
}

/** 节点类型对应的对象名（ref.table）。 */
const objOf = (n: NavNode) => n.ref?.table || n.name

/** 索引、数据流、别名节点的额外菜单项。 */
export function nodeMenu(ctx: DriverNodeContext): MenuItem[] {
  const { conn, node: n } = ctx
  if (!ctx.canWrite) return []
  const done = () => ctx.refresh()
  const target = { db: n.ref?.db || '_', table: objOf(n), name: n.name }
  const act = (action: string, fields?: FormSpec[]) => () => { runEsAction(conn, target, action, fields).then((r) => { if (r) done() }) }
  if (n.kind === 'folder' && n.group === 'templates') {
    return [{ label: t('es.menu.newTemplate'), icon: 'plus', run: () => { openTemplate(conn).then((ok) => { if (ok) done() }) } }]
  }
  if (n.kind === 'index') {
    const closed = n.badge === 'closed'
    return [
      closed ? { label: t('es.menu.open'), icon: 'unlock', run: act('es_open') } : { label: t('es.menu.close'), icon: 'lock', run: act('es_close') },
      { label: t('es.menu.refresh'), icon: 'refresh', disabled: closed, run: act('es_refresh') },
      { label: t('es.menu.flush'), icon: 'save', disabled: closed, run: act('es_flush') },
      { label: t('es.menu.forcemerge'), icon: 'collapse', disabled: closed, run: act('es_forcemerge', forcemergeFields()) },
      { label: t('es.menu.clearCache'), icon: 'filter-x', disabled: closed, run: act('es_clear_cache') },
      { label: t('es.menu.reindex'), icon: 'duplicate', disabled: closed, run: act('es_reindex', reindexFields()) },
      { label: t('es.menu.addAlias'), icon: 'link', run: act('es_add_alias', aliasFields()) },
    ]
  }
  // 数据流，以及有写索引的别名（badge「写」）可以滚动
  if (n.kind === 'datastream' || (n.kind === 'alias' && n.badge)) {
    return [{ label: t('es.menu.rollover'), icon: 'redo', run: act('es_rollover') }]
  }
  return []
}

/** 行的键：_id、_index、_routing（单元格是文本时才带上）。 */
export function rowKey(row: Record<string, Cell>, keyCols: string[]): Record<string, string> | null {
  const key: Record<string, string> = {}
  for (const k of keyCols.length ? keyCols : ['_id', '_index']) {
    const v = row[k]
    if (typeof v === 'string') key[k] = v
    else if (v === null || v === undefined || isNoneCell(v)) continue
  }
  return key._id ? key : null
}

/** 表格与控制台结果的行菜单：编辑（或查看）整篇文档。 */
export function rowMenu(ctx: DriverRowContext): MenuItem[] {
  if (!ctx.table || !('_id' in ctx.row)) return []
  const key = rowKey(ctx.row, ctx.keyCols)
  if (!key) return []
  return [{
    label: t(ctx.editable ? 'es.menu.editDoc' : 'es.menu.viewDoc'), icon: 'code',
    run: () => { openDocEditor({ conn: ctx.conn, db: ctx.db || '_', table: ctx.table, catalog: ctx.catalog, key, editable: ctx.editable }).then((ok) => { if (ok) ctx.reload() }) },
  }]
}

registerDriverUI('elasticsearch', {
  structure: () => import('./IndexStructure.vue'),
  actions: {
    new_index: (ctx) => {
      if (ctx.node.kind === 'folder' && ctx.node.group === 'templates') { openTemplate(ctx.conn).then((ok) => { if (ok) ctx.refresh() }); return }
      openCreateIndex(ctx.conn).then((ok) => { if (ok) ctx.refresh() })
    },
  },
  menu: nodeMenu,
  rowMenu,
})
