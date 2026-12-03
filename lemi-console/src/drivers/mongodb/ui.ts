// MongoDB 的界面扩展（registerDriverUI，docs/drivers/mongodb.md §7.3）：
//   - 结构页（StructurePage.vue）：字段类型分布、索引、校验规则与级别、集合选项，改完预览命令再执行；
//   - 表格与控制台结果的行菜单：编辑（只读时查看）整篇文档、复制为新文档（DocEditor.vue）；
//   - 集合节点的菜单：用 JSON 新增文档；
//   - 通用管理动作的参数：新建库要同时给第一个集合、新建集合可带选项、新建索引的键按 JSON 原文传（复合索引的键顺序有意义）。
import type { MenuItem } from '@/components/ui/Menu.vue'
import type { Conn } from '@/stores/conns'
import type { Cell } from '@/lib/meta'
import type { ActionField, NavNode } from '@/lib/nav'
import { isNoneCell } from '@/lib/cells'
import { openDialog } from '@/lib/dialogs'
import { i18n } from '@/i18n'
import { registerDriverUI, type DriverNodeContext, type DriverRowContext } from '../registry'

export type DocMode = 'edit' | 'view' | 'copy' | 'insert'

const t = (k: string) => i18n.global.t(k) as string

/** 打开整篇文档编辑器；保存成功返回 true。 */
export async function openDocEditor(o: { conn: Conn; db: string; table: string; catalog?: string; mode: DocMode; docKey?: Record<string, Cell> }) {
  const comp = (await import('./DocEditor.vue')).default
  return openDialog<boolean>(comp, o)
}

/** 表格与控制台结果的行菜单：文档结果（有 _id 列、来自某个集合）才有。 */
export function rowMenu(ctx: DriverRowContext): MenuItem[] {
  const id = ctx.row._id
  if (!ctx.table || id === undefined || isNoneCell(id)) return []
  const docKey = { _id: id }
  const target = { conn: ctx.conn, db: ctx.db, table: ctx.table, catalog: ctx.catalog }
  const done = (ok?: boolean) => { if (ok) ctx.reload() }
  const items: MenuItem[] = [{
    label: t(ctx.editable ? 'mongodb.doc.edit' : 'mongodb.doc.view'), icon: 'code',
    run: () => { openDocEditor({ ...target, mode: ctx.editable ? 'edit' : 'view', docKey }).then(done) },
  }]
  if (ctx.editable) items.push({ label: t('mongodb.doc.copy'), icon: 'duplicate', run: () => { openDocEditor({ ...target, mode: 'copy', docKey }).then(done) } })
  return items
}

/** 集合节点的菜单：用 JSON 新增文档。 */
export function nodeMenu(ctx: DriverNodeContext): MenuItem[] {
  const n = ctx.node
  if (!ctx.canWrite || n.kind !== 'collection' || n.system || !n.ref?.table) return []
  return [{
    label: t('mongodb.doc.insert'), icon: 'new-page',
    run: () => { openDocEditor({ conn: ctx.conn, db: n.ref.db || '', table: n.ref.table!, catalog: n.ref.catalog, mode: 'insert' }).then((ok) => { if (ok) ctx.refresh() }) },
  }]
}

/** 通用管理动作对话框的参数（与服务端 PlanAction 的约定一致，docs/drivers/mongodb.md §8）。 */
export function mongoActionFields(action: string, _node: NavNode): ActionField[] | undefined {
  switch (action) {
    case 'create_database':
      return [
        { key: 'name', type: 'text', required: true },
        { key: 'collection', type: 'text', required: true, label: 'mongodb.act.collection' },
      ]
    case 'new_collection':
      return [
        { key: 'name', type: 'text', required: true },
        { key: 'options', type: 'json', raw: true, label: 'mongodb.act.options', placeholder: '{"capped": true, "size": 1048576}' },
      ]
    case 'new_index':
      return [
        { key: 'body', type: 'json', raw: true, required: true, label: 'mongodb.act.indexKeys', placeholder: '{"age": 1}' },
        { key: 'name', type: 'text', label: 'mongodb.act.indexName' },
      ]
  }
  return undefined
}

registerDriverUI('mongodb', {
  structure: () => import('./StructurePage.vue'),
  menu: nodeMenu,
  rowMenu,
  actionFields: mongoActionFields,
})
